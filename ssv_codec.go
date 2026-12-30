package xapi

import (
	"fmt"
	"io"
	"strings"

	driver "github.com/Clickin/xapi-go/internal/conformance/codec"
)

const (
	ssvRS = "\x1e"
	ssvUS = "\x1f"
)

func encodeSSV(w io.Writer, src any, o options, p Profile) error {
	doc, err := wireDocumentFromValue(src, o, p)
	if err != nil {
		return err
	}
	const unit, record = ssvUS, ssvRS
	profile := p.String()
	var b strings.Builder
	write := func(s string) { b.WriteString(s); b.WriteString(record) }
	write("SSV:UTF-8")
	for _, param := range doc.parameters {
		s, err := driver.EncodeSSVParameter(param, profile, unit, record)
		if err != nil {
			return err
		}
		write(s)
	}
	for i, d := range doc.datasets {
		if strings.Contains(d.id, unit) || strings.Contains(d.id, record) {
			return fmt.Errorf("xapi: dataset id contains SSV separator")
		}
		write("Dataset:" + d.id)
		if len(d.constants) > 0 {
			b.WriteString("_Const_")
			for _, c := range d.constants {
				s, err := driver.EncodeSSVConstant(c, profile, unit, record)
				if err != nil {
					return err
				}
				b.WriteString(unit)
				b.WriteString(s)
			}
			b.WriteString(record)
		}
		if len(d.columns) == 0 {
			return fmt.Errorf("xapi: SSV dataset %q has no columns", d.id)
		}
		b.WriteString("_RowType_")
		for _, c := range d.columns {
			s, err := driver.EncodeSSVColumn(c, unit, record)
			if err != nil {
				return err
			}
			b.WriteString(unit)
			b.WriteString(s)
		}
		b.WriteString(record)
		for j := range d.rows {
			for r := &d.rows[j]; r != nil; r = r.original {
				if r.typ == rowOriginal {
					b.WriteByte('O')
				} else {
					b.WriteString(rowTypeJSON(r.typ))
				}
				for k, c := range r.values {
					s, err := driver.EncodeSSVTypedCell(d.columns[k].Type, c, profile, unit, record)
					if err != nil {
						return err
					}
					b.WriteString(unit)
					b.WriteString(s)
				}
				b.WriteString(record)
				if int64(b.Len()) > o.limits.MaxDocumentBytes {
					return errDocumentLimit
				}
			}
		}
		if p == NexacroSSV || i+1 < len(doc.datasets) {
			write("")
		}
	}
	if p == NexacroSSV && len(doc.datasets) == 0 {
		write("")
	}
	if int64(b.Len()) > o.limits.MaxDocumentBytes {
		return errDocumentLimit
	}
	_, err = io.WriteString(w, b.String())
	return err
}

func decodeSSV(r io.Reader, dst any, o options, p Profile) error {
	b, err := readWireBytes(r, o.limits.MaxDocumentBytes)
	if err != nil {
		return err
	}
	text := driver.SSVText(b)
	const unit, record = ssvUS, ssvRS
	header, text, _ := strings.Cut(text, record)
	if header == "SSV:" {
		return fmt.Errorf("xapi: empty SSV code page")
	}
	var doc wireDocument
	params := map[string]int{}
	var d *wireDataset
	profile := p.String()
	for rec := range strings.SplitSeq(text, record) {
		if rec == "" {
			d = nil
			continue
		}
		if d == nil {
			if id, ok := strings.CutPrefix(rec, "Dataset:"); ok {
				if id == "" {
					return fmt.Errorf("xapi: empty SSV dataset id")
				}
				if len(doc.datasets) >= o.limits.MaxDatasets {
					return fmt.Errorf("xapi: dataset limit exceeded")
				}
				doc.datasets = append(doc.datasets, wireDataset{id: id})
				d = &doc.datasets[len(doc.datasets)-1]
				continue
			}
			for part := range strings.SplitSeq(rec, unit) {
				if part == "" {
					continue
				}
				param, ok, err := driver.ParseSSVParameter(part, profile)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
				if err := checkWireValue(param.Type, param.Lexical, o); err != nil {
					return err
				}
				if i, ok := params[param.ID]; ok {
					doc.parameters[i] = param
				} else {
					params[param.ID] = len(doc.parameters)
					doc.parameters = append(doc.parameters, param)
				}
			}
			continue
		}
		kind, rest, has := strings.Cut(rec, unit)
		if kind == "_Const_" || kind == "_RowType_" {
			if len(d.columns)+len(d.constants)+strings.Count(rec, unit) > o.limits.MaxColumns {
				return fmt.Errorf("xapi: column limit exceeded")
			}
			if kind == "_Const_" {
				cs, err := driver.ParseSSVConstants(rec, profile, unit)
				if err != nil {
					return err
				}
				for _, c := range cs {
					if err := checkWireValue(c.Type, c.Value.Lexical, o); err != nil {
						return err
					}
				}
				d.constants = append(d.constants, cs...)
			} else {
				cs, err := driver.ParseSSVColumns(rec, unit)
				if err != nil {
					return err
				}
				d.columns = append(d.columns, cs...)
			}
			continue
		}
		if len(kind) != 1 || !strings.Contains("NIUDO", kind) || len(d.columns) == 0 {
			continue
		}
		original := kind == "O"
		if original {
			if len(d.rows) == 0 || d.rows[len(d.rows)-1].typ != RowUpdate {
				continue
			}
		} else if doc.rowCount >= o.limits.MaxRows {
			return fmt.Errorf("xapi: row limit exceeded")
		}
		row := wireRow{typ: parseRowType(kind)}
		if has {
			row.values = doc.cells.take(min(len(d.columns), 1+strings.Count(rest, unit)))[:0]
			for value := range strings.SplitSeq(rest, unit) {
				if len(row.values) == len(d.columns) {
					break
				}
				typ := d.columns[len(row.values)].Type
				if typ != "BLOB" && int64(len(value)) > o.limits.MaxScalarBytes {
					return fmt.Errorf("xapi: scalar limit exceeded")
				}
				c := driver.SSVRowCell(value, typ, profile, original)
				if err := checkWireValue(typ, c.Lexical, o); err != nil {
					return err
				}
				row.values = append(row.values, c)
			}
		}
		if original {
			org := row
			d.rows[len(d.rows)-1].original = &org
		} else {
			doc.rowCount++
			d.rows = append(d.rows, row)
		}
	}
	return applyWireDocument(dst, doc, o, p)
}
