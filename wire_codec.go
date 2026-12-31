package xapi

import (
	"encoding/base64"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"

	driver "github.com/Clickin/xapi-go/internal/conformance/codec"
	"github.com/Clickin/xapi-go/internal/conformance/protocol"
)

type wireRow struct {
	typ      RowType
	values   []protocol.Cell
	original *wireRow
}
type wireDataset struct {
	id        string
	constants []protocol.ConstColumn
	columns   []protocol.Column
	rows      []wireRow
}

// Allocate only transmitted cells, including for short SSV rows.
type cellBlock []protocol.Cell

func (b *cellBlock) take(n int) []protocol.Cell {
	if len(*b) < n {
		size := 256
		if *b == nil {
			size = 8
		}
		*b = make([]protocol.Cell, max(n, size))
	}
	cells := (*b)[:n:n]
	*b = (*b)[n:]
	return cells
}

type wireDocument struct {
	cells      cellBlock
	rowCount   int
	parameters []protocol.Parameter
	datasets   []wireDataset
}

func wireDocumentFromValue(src any, o options, p Profile) (wireDocument, error) {
	v := reflect.Indirect(reflect.ValueOf(src))
	if !v.IsValid() {
		return wireDocument{}, fmt.Errorf("xapi: nil source")
	}
	s, err := compileSchema(v.Type())
	if err != nil {
		return wireDocument{}, err
	}
	if err = enforceSchemaLimits(s, o); err != nil {
		return wireDocument{}, err
	}
	if err = enforceValueLimits(v, s, o); err != nil {
		return wireDocument{}, err
	}
	var doc wireDocument
	var text scalarBuffer
	for i := range s.params {
		f := &s.params[i]
		c, err := wireField(v, f, o, p, &text)
		if err != nil {
			return wireDocument{}, &PathError{Path: f.name, Err: err}
		}
		if c.State != "missing" {
			doc.parameters = append(doc.parameters, protocol.Parameter{ID: f.name, Type: f.typ, State: c.State, Lexical: c.Lexical})
		}
	}
	for i := range s.datasets {
		sd := &s.datasets[i]
		wd := wireDataset{
			id:        sd.name,
			columns:   make([]protocol.Column, 0, len(sd.columns)),
			constants: make([]protocol.ConstColumn, 0, len(sd.constants)),
		}
		for _, f := range sd.columns {
			wd.columns = append(wd.columns, protocol.Column{ID: f.name, Type: f.typ, Size: wireSize(f.size)})
		}
		for _, f := range sd.constants {
			c := protocol.Cell{State: "value", Lexical: f.constValue}
			if !f.hasConstValue {
				c, err = wireField(reflect.Zero(sd.elem), &f, o, p, &text)
				if err != nil {
					return wireDocument{}, &PathError{Path: wd.id + "." + f.name, Err: err}
				}
			}
			if c.State == "missing" {
				c.State = "null"
			}
			if c.State != "raw" {
				if err := checkWireValue(f.typ, c.Lexical, o); err != nil {
					return wireDocument{}, err
				}
			}
			c.State, c.Lexical = driver.NormalizeConstScalar(f.typ, c.State, c.Lexical)
			wd.constants = append(wd.constants, protocol.ConstColumn{ID: f.name, Type: f.typ, Size: wireSize(f.size), Value: c})
		}
		rows := v.FieldByIndex(sd.index)
		if rows.Len() > o.limits.MaxRows-doc.rowCount {
			return wireDocument{}, fmt.Errorf("xapi: row limit exceeded")
		}
		doc.rowCount += rows.Len()
		wd.rows = make([]wireRow, 0, rows.Len())
		// Encoders know the row width. Bound speculative allocation before validation.
		const maxBlockCells = 1 << 14
		var cells cellBlock
		for j := range rows.Len() {
			if width := len(sd.columns); len(cells) < width {
				cells = make(cellBlock, width*min(rows.Len()-j, max(1, maxBlockCells/width)))
			}
			status, current, original := xmlRowParts(sd, rows.Index(j))
			row := wireRow{typ: status, values: cells.take(len(sd.columns))}
			if status == RowUpdate {
				row.original = &wireRow{typ: rowOriginal, values: doc.cells.take(len(sd.columns))}
			}
			for k := range sd.columns {
				f := &sd.columns[k]
				c, e := wireField(current, f, o, p, &text)
				if e != nil {
					return wireDocument{}, &PathError{Path: fmt.Sprintf("%s[%d].%s", sd.name, j, f.name), Err: e}
				}
				if row.original != nil {
					org := protocol.Cell{State: "missing"}
					if original.IsValid() {
						org, e = wireField(original, f, o, p, &text)
						if e != nil {
							return wireDocument{}, &PathError{Path: fmt.Sprintf("%s[%d].OrgRow.%s", sd.name, j, f.name), Err: e}
						}
					}
					row.original.values[k] = org
					if c.State == "missing" {
						c = org
					}
				}
				row.values[k] = c
			}
			wd.rows = append(wd.rows, row)
		}
		wd.liveFirst()
		doc.datasets = append(doc.datasets, wd)
	}
	return doc, nil
}

func (s *scalarBuffer) integer(n int64) string {
	var buf [20]byte
	s.Reset()
	s.Write(strconv.AppendInt(buf[:0], n, 10))
	return s.String()
}

func wireSize(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func wireField(row reflect.Value, f *field, o options, p Profile, text *scalarBuffer) (protocol.Cell, error) {
	v, missing, null := f.plan.state(row.FieldByIndex(f.index))
	if missing {
		return protocol.Cell{State: "missing"}, nil
	}
	if null {
		return protocol.Cell{State: "null"}, nil
	}
	var s string
	if f.typ == "BLOB" {
		var data []byte
		src, _ := v.Interface().(BlobSource)
		if src == nil && v.CanAddr() {
			src, _ = v.Addr().Interface().(BlobSource)
		}
		if src != nil {
			if src.Size() > o.limits.MaxBlobBytes {
				return protocol.Cell{}, fmt.Errorf("blob exceeds limit")
			}
			r, err := src.Open()
			if err != nil {
				return protocol.Cell{}, err
			}
			limit := min(o.limits.MaxBlobBytes, o.limits.MaxDocumentBytes)
			if p.binary() {
				limit = min(limit, binaryMaxPayload)
			}
			data, err = io.ReadAll(io.LimitReader(r, min(limit, math.MaxInt64-1)+1))
			closeErr := r.Close()
			if err != nil {
				return protocol.Cell{}, err
			}
			if closeErr != nil {
				return protocol.Cell{}, closeErr
			}
			if int64(len(data)) > o.limits.MaxBlobBytes {
				return protocol.Cell{}, fmt.Errorf("blob exceeds limit")
			}
			if int64(len(data)) > limit {
				return protocol.Cell{}, errDocumentLimit
			}
		} else if v.Kind() == reflect.Slice {
			data = v.Bytes()
		} else {
			return protocol.Cell{}, fmt.Errorf("invalid BLOB source")
		}
		if int64(len(data)) > o.limits.MaxBlobBytes {
			return protocol.Cell{}, fmt.Errorf("blob exceeds limit")
		}
		if p.binary() {
			if len(data) > binaryMaxPayload {
				return protocol.Cell{}, errDocumentLimit
			}
			return protocol.Cell{State: "raw", Lexical: string(data)}, nil
		}
		s = base64.StdEncoding.EncodeToString(data)
	} else if f.plan.enc == encInt {
		s = text.integer(v.Int())
	} else {
		var err error
		s, err = f.plan.encode(v, f.typ)
		if err != nil {
			return protocol.Cell{}, err
		}
	}
	if s == "" {
		return protocol.Cell{State: "empty"}, nil
	}
	state := "value"
	if !f.constant {
		state, s = driver.NormalizeUpperScalar(f.typ, state, s)
	}
	return protocol.Cell{State: state, Lexical: s}, nil
}

// Java keeps removed rows in a separate list, after all live rows.
func (d *wireDataset) liveFirst() {
	var removed []wireRow
	n := 0
	for i, r := range d.rows {
		if r.typ == RowDelete {
			removed = append(removed, r)
			continue
		}
		if i != n {
			d.rows[n] = r
		}
		n++
	}
	d.rows = append(d.rows[:n], removed...)
}

func decodeWire(r io.Reader, b []byte, dst any, o options, p Profile) error {
	maxBytes := o.limits.MaxDocumentBytes
	if p.binary() {
		maxBytes = min(maxBytes, binaryMaxPayload)
	}
	if maxBytes == 0 || int64(len(b)) > maxBytes {
		return errDocumentLimit
	}
	var err error
	if r != nil {
		b, err = io.ReadAll(&documentReader{r: r, max: maxBytes})
		if err != nil {
			return err
		}
	}
	if driver.IsZlib(b) {
		b, err = driver.InflateZlibLimit(b, min(maxBytes, math.MaxInt64-1))
		if err != nil {
			return err
		}
	}
	if p.ssv() {
		return decodeSSV(b, dst, o, p)
	}
	doc, err := parseBinary(b, o)
	if err != nil {
		return err
	}
	return applyWireDocument(dst, doc, o, p)
}

func applyWireDocument(dst any, doc wireDocument, o options, p Profile) error {
	v := reflect.ValueOf(dst)
	if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("xapi: destination must be pointer to struct")
	}
	root := v.Elem()
	s, err := compileSchema(root.Type())
	if err != nil {
		return err
	}
	if err = enforceSchemaLimits(s, o); err != nil {
		return err
	}
	for _, param := range doc.parameters {
		for i := range s.params {
			f := &s.params[i]
			if f.name == param.ID {
				c := protocol.Cell{State: param.State, Lexical: param.Lexical}
				// Tag 41 carries DATETIME even for DATE and TIME parameters.
				if p.binary() && param.Type == "DATETIME" && len(c.Lexical) == 17 {
					switch f.typ {
					case "DATE":
						c.Lexical = c.Lexical[:8]
					case "TIME":
						c.Lexical = c.Lexical[8:]
					}
				}
				if err := assignWireCell(root.FieldByIndex(f.index), c, f, o); err != nil {
					return &PathError{Path: param.ID, Err: err}
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, wd := range doc.datasets {
		var d *dataset
		for i := range s.datasets {
			if s.datasets[i].name == wd.id {
				d = &s.datasets[i]
				break
			}
		}
		if d == nil {
			if o.unknown == ErrorUnknownColumns || o.strict {
				return fmt.Errorf("xapi: unknown dataset %q", wd.id)
			}
			continue
		}
		seen[d.name] = true
		fields := make([]*field, len(wd.columns))
		var optionalColumns []int
		for i, col := range wd.columns {
			if k, ok := d.lookup[col.ID]; ok {
				fields[i] = &d.fields[k]
				if fields[i].plan.optionalType {
					optionalColumns = append(optionalColumns, i)
				}
			} else if o.unknown == ErrorUnknownColumns {
				return fmt.Errorf("xapi: unknown column %s.%s", wd.id, col.ID)
			}
		}
		if o.unknown == ErrorUnknownColumns {
			for _, col := range wd.constants {
				if _, ok := d.lookup[col.ID]; !ok {
					return fmt.Errorf("xapi: unknown column %s.%s", wd.id, col.ID)
				}
			}
		}
		target := root.FieldByIndex(d.index)
		wd.liveFirst()
		target.Grow(len(wd.rows))
		entry := reflect.New(target.Type().Elem()).Elem()
		apply := func(rv reflect.Value, r wireRow) error {
			for _, col := range wd.constants {
				if k, ok := d.lookup[col.ID]; ok {
					f := &d.fields[k]
					if err := assignWireCell(rv.FieldByIndex(f.index), col.Value, f, o); err != nil {
						return fmt.Errorf("%s: %w", f.name, err)
					}
				}
			}
			// A declared column beyond the end of a short row is null in Java.
			for _, k := range optionalColumns {
				if k >= len(r.values) {
					if err := assignNull(rv.FieldByIndex(fields[k].index)); err != nil {
						return err
					}
				}
			}
			for k, c := range r.values {
				if f := fields[k]; f != nil {
					if err := assignWireCell(rv.FieldByIndex(f.index), c, f, o); err != nil {
						return fmt.Errorf("%s: %w", f.name, err)
					}
				}
			}
			return nil
		}
		for i, r := range wd.rows {
			entry.SetZero()
			current := entry
			if d.tracked {
				entry.Field(0).SetUint(uint64(r.typ))
				current = entry.Field(1)
			}
			if err := apply(current, r); err != nil {
				return &PathError{Path: fmt.Sprintf("%s[%d]", wd.id, i), Err: err}
			}
			if d.rowTypeIndex != nil {
				current.FieldByIndex(d.rowTypeIndex).SetUint(uint64(r.typ))
			}
			if r.original != nil && (d.tracked || d.orgRowIndex != nil) && wd.hasOriginal(r.original) {
				org := reflect.New(d.elem)
				if err := apply(org.Elem(), *r.original); err != nil {
					return &PathError{Path: fmt.Sprintf("%s[%d].OrgRow", wd.id, i), Err: err}
				}
				if d.tracked {
					entry.FieldByName("Original").Set(org)
				} else {
					entry.FieldByIndex(d.orgRowIndex).Set(org)
				}
			}
			appendReflect(target, entry)
		}
	}
	if o.missing == ErrorMissingDatasets {
		for _, d := range s.datasets {
			if !seen[d.name] {
				return fmt.Errorf("xapi: missing dataset %q", d.name)
			}
		}
	}
	return nil
}

func (d *wireDataset) hasOriginal(r *wireRow) bool {
	for _, c := range r.values {
		if c.State != "null" && c.State != "missing" {
			return true
		}
	}
	for _, c := range d.constants {
		if c.Value.State != "null" && c.Value.State != "missing" {
			return true
		}
	}
	return false
}

func assignWireCell(dst reflect.Value, c protocol.Cell, f *field, o options) error {
	switch c.State {
	case "missing", "":
		return nil
	case "null":
		return assignNull(dst)
	case "raw":
		if f.typ == "BLOB" {
			return assignBlobBytes(dst, []byte(c.Lexical))
		}
	}
	// The driver has already converted dates, including lenient dates and
	// literal constant columns that don't follow Go time layouts.
	return assignCompatible(dst, c.Lexical, f.typ, o.limits.MaxBlobBytes, o.base64WS)
}

func checkWireValue(typ, lexical string, o options) error {
	if typ == "BLOB" || typ == "FILE" {
		if int64(base64.RawStdEncoding.DecodedLen(len(strings.TrimRight(lexical, "=")))) > o.limits.MaxBlobBytes {
			return fmt.Errorf("xapi: blob limit exceeded")
		}
	} else if int64(len(lexical)) > o.limits.MaxScalarBytes {
		return fmt.Errorf("xapi: scalar limit exceeded")
	}
	return nil
}
