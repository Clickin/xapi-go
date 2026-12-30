package xapi

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strconv"

	driver "github.com/Clickin/xapi-go/internal/conformance/codec"
	"github.com/Clickin/xapi-go/internal/conformance/protocol"
)

const (
	binaryVariableMark = uint16(0xfe10)
	binaryDatasetMark  = uint16(0xfe01)
	binaryVersion      = uint16(5000)
	binaryMaxPayload   = 10 << 20
	binaryMaxCount     = 100000
)

type binaryReader struct{ data []byte }

func newBinaryReader(b []byte) *binaryReader { return &binaryReader{b} }
func (r *binaryReader) remaining() int       { return len(r.data) }
func (r *binaryReader) bytes(n int) ([]byte, error) {
	if n < 0 || n > len(r.data) {
		return nil, io.ErrUnexpectedEOF
	}
	b := r.data[:n:n]
	r.data = r.data[n:]
	return b, nil
}
func (r *binaryReader) u16() (uint16, error) {
	b, e := r.bytes(2)
	if e != nil {
		return 0, e
	}
	return binary.BigEndian.Uint16(b), nil
}
func (r *binaryReader) length() (int, error) {
	first, e := r.u16()
	if e != nil {
		return 0, e
	}
	if first&0x8000 == 0 {
		return int(first), nil
	}
	low, e := r.u16()
	if e != nil {
		return 0, e
	}
	n := (uint32(first&0x7fff) << 16) | uint32(low)
	if n > binaryMaxPayload {
		return 0, fmt.Errorf("xapi: binary length exceeds limit")
	}
	return int(n), nil
}
func (r *binaryReader) shortString() (string, error) {
	n, e := r.u16()
	if e != nil {
		return "", e
	}
	b, e := r.bytes(int(n))
	return string(b), e
}

func decodeBinary(r io.Reader, dst any, o options, p Profile) error {
	b, e := readWireBytes(r, min(o.limits.MaxDocumentBytes, binaryMaxPayload))
	if e != nil {
		return e
	}
	doc, e := parseBinary(b, o)
	if e != nil {
		return e
	}
	return applyWireDocument(dst, doc, o, p)
}
func parseBinary(b []byte, o options) (wireDocument, error) {
	if len(b) == 0 {
		return wireDocument{}, fmt.Errorf("xapi: empty PlatformBinary payload")
	}
	if len(b) > binaryMaxPayload {
		return wireDocument{}, fmt.Errorf("xapi: binary payload exceeds limit")
	}
	r := newBinaryReader(b)
	doc := wireDocument{}
	mark, e := r.u16()
	if e != nil {
		return doc, e
	}
	if mark == binaryVariableMark {
		if e = readBinaryVariables(r, &doc, o); e != nil {
			return doc, e
		}
	} else if mark == binaryDatasetMark {
		if e = readBinaryDataset(r, &doc, o); e != nil {
			return doc, e
		}
	} else {
		return doc, fmt.Errorf("xapi: invalid PlatformBinary mark 0x%04x", mark)
	}
	for r.remaining() > 0 {
		mark, e = r.u16()
		if e != nil {
			return doc, e
		}
		if mark != binaryDatasetMark {
			return doc, fmt.Errorf("xapi: invalid PlatformBinary dataset mark 0x%04x", mark)
		}
		if e = readBinaryDataset(r, &doc, o); e != nil {
			return doc, e
		}
	}
	return doc, nil
}
func readBinaryVariables(r *binaryReader, doc *wireDocument, o options) error {
	v, e := r.u16()
	if e != nil {
		return e
	}
	if v != binaryVersion {
		return fmt.Errorf("xapi: invalid PlatformBinary version %d", v)
	}
	n, e := r.length()
	if e != nil {
		return e
	}
	block, e := r.bytes(n)
	if e != nil {
		return e
	}
	br := newBinaryReader(block)
	count, e := br.u16()
	if e != nil {
		return e
	}
	var text scalarBuffer
	for i := 0; i < int(count); i++ {
		id, e := br.shortString()
		if e != nil {
			return e
		}
		tag, e := br.u16()
		if e != nil {
			return e
		}
		typ := driver.BinaryVariantType(tag)
		c, e := readBinaryCell(br, tag, typ, o, &text)
		if e != nil {
			return e
		}
		doc.parameters = append(doc.parameters, protocol.Parameter{ID: id, Type: typ, State: c.State, Lexical: c.Lexical})
	}
	return ensureBinaryBlockEmpty(br, "variables")
}
func readBinaryDataset(r *binaryReader, doc *wireDocument, o options) error {
	if len(doc.datasets) >= o.limits.MaxDatasets {
		return fmt.Errorf("xapi: dataset limit exceeded")
	}
	v, e := r.u16()
	if e != nil {
		return e
	}
	if v != binaryVersion {
		return fmt.Errorf("xapi: invalid PlatformBinary version %d", v)
	}
	n, e := r.length()
	if e != nil {
		return e
	}
	header, e := r.bytes(n)
	if e != nil {
		return e
	}
	hr := newBinaryReader(header)
	alias, e := hr.shortString()
	if e != nil {
		return e
	}
	mark, e := hr.u16()
	if e != nil || mark != binaryVariableMark {
		return fmt.Errorf("xapi: invalid PlatformBinary constant mark")
	}
	v, e = hr.u16()
	if e != nil || v != binaryVersion {
		return fmt.Errorf("xapi: invalid PlatformBinary constant version")
	}
	n, e = hr.length()
	if e != nil {
		return e
	}
	cb, e := hr.bytes(n)
	if e != nil {
		return e
	}
	cr := newBinaryReader(cb)
	cc, e := cr.u16()
	if e != nil {
		return e
	}
	if int(cc) > o.limits.MaxColumns {
		return fmt.Errorf("xapi: too many binary constants")
	}
	var text scalarBuffer
	d := wireDataset{id: alias}
	for i := 0; i < int(cc); i++ {
		id, e := cr.shortString()
		if e != nil {
			return e
		}
		tag, e := cr.u16()
		if e != nil {
			return e
		}
		typ := driver.BinaryVariantType(tag)
		c, e := readBinaryCell(cr, tag, typ, o, &text)
		if e != nil {
			return e
		}
		d.constants = append(d.constants, protocol.ConstColumn{ID: id, Type: typ, Value: c})
	}
	if e = ensureBinaryBlockEmpty(cr, "constants"); e != nil {
		return e
	}
	count, e := hr.u16()
	if e != nil {
		return e
	}
	if int(count)+int(cc) > o.limits.MaxColumns {
		return fmt.Errorf("xapi: column limit exceeded")
	}
	for i := 0; i < int(count); i++ {
		id, e := hr.shortString()
		if e != nil {
			return e
		}
		code, e := hr.u16()
		if e != nil {
			return e
		}
		_, e = hr.u16()
		if e != nil {
			return e
		}
		attr, e := hr.u16()
		if e != nil {
			return e
		}
		c := protocol.Column{ID: id, Type: driver.BinaryColumnType(code)}
		if attr&0xf000 == 0x6000 {
			n, e := hr.u16()
			if e != nil {
				return e
			}
			_, e = hr.bytes(int(n))
			if e != nil {
				return e
			}
		}
		d.columns = append(d.columns, c)
	}
	if hr.remaining() != 0 {
		return fmt.Errorf("xapi: trailing PlatformBinary header")
	}
	for {
		rowLen, e := r.length()
		if e != nil {
			return e
		}
		rowCode, e := r.u16()
		if e != nil {
			return e
		}
		if rowLen == 0 && rowCode == 0 {
			break
		}
		if rowLen < 2 {
			return fmt.Errorf("xapi: invalid binary row length")
		}
		if doc.rowCount >= o.limits.MaxRows || len(d.rows) >= binaryMaxCount {
			return fmt.Errorf("xapi: row limit exceeded")
		}
		body, e := r.bytes(rowLen - 2)
		if e != nil {
			return e
		}
		rr := newBinaryReader(body)
		row, e := readBinaryRow(rr, &doc.cells, &text, d.columns, binaryRowType(rowCode), o)
		if e != nil {
			return e
		}
		if row.typ == RowUpdate {
			org, e := readBinaryRow(rr, &doc.cells, &text, d.columns, rowOriginal, o)
			if e != nil {
				return e
			}
			row.original = &org
		}
		if rr.remaining() != 0 {
			return fmt.Errorf("xapi: trailing binary row")
		}
		doc.rowCount++
		d.rows = append(d.rows, row)
	}
	doc.datasets = append(doc.datasets, d)
	return nil
}
func ensureBinaryBlockEmpty(r *binaryReader, kind string) error {
	if r.remaining() != 0 {
		return fmt.Errorf("xapi: trailing binary %s block", kind)
	}
	return nil
}
func readBinaryRow(r *binaryReader, cells *cellBlock, text *scalarBuffer, cols []protocol.Column, typ RowType, o options) (wireRow, error) {
	count, e := r.u16()
	if e != nil {
		return wireRow{}, e
	}
	if int(count) > r.remaining()/2 {
		return wireRow{}, io.ErrUnexpectedEOF
	}
	row := wireRow{typ: typ, values: cells.take(min(int(count), len(cols)))}
	for i := range int(count) {
		tag, e := r.u16()
		if e != nil {
			return wireRow{}, e
		}
		t := driver.BinaryVariantType(tag)
		if i < len(cols) {
			t = cols[i].Type
		}
		c, e := readBinaryCell(r, tag, t, o, text)
		if e != nil {
			return wireRow{}, e
		}
		if i < len(cols) {
			row.values[i] = c
		}
	}
	return row, nil
}
func readBinaryCell(r *binaryReader, tag uint16, typ string, o options, text *scalarBuffer) (protocol.Cell, error) {
	var s string
	switch tag {
	case 0, 1:
		return protocol.Cell{State: "null"}, nil
	case 2:
		n, e := r.u16()
		if e != nil {
			return protocol.Cell{}, e
		}
		s = strconv.FormatBool(n != 0)
	case 3:
		b, e := r.bytes(4)
		if e != nil {
			return protocol.Cell{}, e
		}
		s = text.integer(int64(int32(binary.BigEndian.Uint32(b))))
	case 4, 41:
		b, e := r.bytes(8)
		if e != nil {
			return protocol.Cell{}, e
		}
		n := math.Float64frombits(binary.BigEndian.Uint64(b))
		if tag == 41 {
			s = driver.FormatBinaryEpoch(n, typ)
		} else {
			s = driver.JavaDouble(n)
		}
	case 21, 26, 40:
		n, e := r.length()
		if e != nil {
			return protocol.Cell{}, e
		}
		b, e := r.bytes(n)
		if e != nil {
			return protocol.Cell{}, e
		}
		if tag == 26 || typ == "BLOB" {
			if int64(n) > o.limits.MaxBlobBytes {
				return protocol.Cell{}, fmt.Errorf("xapi: blob limit exceeded")
			}
			return protocol.Cell{State: "raw", Lexical: string(b)}, nil
		}
		if int64(n) > o.limits.MaxScalarBytes {
			return protocol.Cell{}, fmt.Errorf("xapi: scalar limit exceeded")
		}
		text.Reset()
		text.Write(b)
		s = text.String()
	default:
		return protocol.Cell{}, fmt.Errorf("xapi: invalid PlatformBinary value type 0x%04x", tag)
	}
	if int64(len(s)) > o.limits.MaxScalarBytes {
		return protocol.Cell{}, fmt.Errorf("xapi: scalar limit exceeded")
	}
	if s == "" {
		return protocol.Cell{State: "empty"}, nil
	}
	return protocol.Cell{State: "value", Lexical: s}, nil
}

func binaryRowType(code uint16) RowType {
	switch code {
	case 2:
		return RowInsert
	case 4:
		return RowUpdate
	case 8:
		return RowDelete
	default:
		return RowNormal
	}
}

func encodeBinary(w io.Writer, src any, o options, p Profile) error {
	doc, e := wireDocumentFromValue(src, o, p)
	if e != nil {
		return e
	}
	var out bytes.Buffer
	if len(doc.parameters) > math.MaxUint16 {
		return fmt.Errorf("xapi: too many binary variables")
	}
	if len(doc.parameters) > 0 {
		vars := &bytes.Buffer{}
		writeU16(vars, uint16(len(doc.parameters)))
		for _, v := range doc.parameters {
			if e = writeBinaryShortString(vars, v.ID); e != nil {
				return e
			}
			if e = writeBinaryTyped(vars, v.Type, driver.BinaryPrimitiveNullAsZero(v.Type, protocol.Cell{State: v.State, Lexical: v.Lexical})); e != nil {
				return e
			}
		}
		writeU16(&out, binaryVariableMark)
		writeU16(&out, binaryVersion)
		writeBinaryLength(&out, vars.Len())
		out.Write(vars.Bytes())
	}
	for _, d := range doc.datasets {
		if e = writeBinaryDataset(&out, d, min(o.limits.MaxDocumentBytes, binaryMaxPayload)); e != nil {
			return e
		}
	}
	if int64(out.Len()) > min(o.limits.MaxDocumentBytes, binaryMaxPayload) {
		return errDocumentLimit
	}
	_, e = w.Write(out.Bytes())
	return e
}
func writeBinaryDataset(out *bytes.Buffer, d wireDataset, maxBytes int64) error {
	if len(d.rows) > binaryMaxCount || len(d.columns) > math.MaxUint16 || len(d.constants) > math.MaxUint16 {
		return fmt.Errorf("xapi: binary count exceeds limit")
	}
	header := &bytes.Buffer{}
	if e := writeBinaryShortString(header, d.id); e != nil {
		return e
	}
	cb := &bytes.Buffer{}
	writeU16(cb, uint16(len(d.constants)))
	for _, c := range d.constants {
		if e := writeBinaryShortString(cb, c.ID); e != nil {
			return e
		}
		if e := writeBinaryTyped(cb, c.Type, driver.BinaryConstCell(c.Type, c.Value)); e != nil {
			return e
		}
	}
	writeU16(header, binaryVariableMark)
	writeU16(header, binaryVersion)
	writeBinaryLength(header, cb.Len())
	header.Write(cb.Bytes())
	writeU16(header, uint16(len(d.columns)))
	for _, c := range d.columns {
		if e := writeBinaryShortString(header, c.ID); e != nil {
			return e
		}
		writeU16(header, driver.BinaryColumnCode(c.Type))
		size := c.Size
		if size == "" {
			size = driver.DefaultWireSize(c.Type)
		}
		n, e := strconv.ParseUint(size, 10, 16)
		if e != nil {
			return e
		}
		writeU16(header, uint16(n))
		writeU16(header, 1)
	}
	writeU16(out, binaryDatasetMark)
	writeU16(out, binaryVersion)
	writeBinaryLength(out, header.Len())
	out.Write(header.Bytes())
	var body bytes.Buffer
	for _, row := range d.rows {
		body.Reset()
		writeU16(&body, binaryRowCode(row.typ))
		for r := &row; r != nil; r = r.original {
			writeU16(&body, uint16(len(d.columns)))
			for i, c := range d.columns {
				if e := writeBinaryTyped(&body, c.Type, r.values[i]); e != nil {
					return e
				}
			}
		}
		writeBinaryLength(out, body.Len())
		out.Write(body.Bytes())
		if int64(out.Len()) > maxBytes {
			return errDocumentLimit
		}
	}
	writeU32(out, 0)
	return nil
}
func writeBinaryTyped(out *bytes.Buffer, typ string, c protocol.Cell) error {
	if c.State == "raw" {
		writeU16(out, 26)
		writeBinaryLength(out, len(c.Lexical))
		out.WriteString(c.Lexical)
		return nil
	}
	return driver.WriteBinaryTypedValue(out, typ, c)
}
func binaryRowCode(t RowType) uint16 {
	switch t {
	case RowInsert:
		return 2
	case RowUpdate:
		return 4
	case RowDelete:
		return 8
	default:
		return 1
	}
}

func writeU16(b *bytes.Buffer, n uint16) {
	var x [2]byte
	binary.BigEndian.PutUint16(x[:], n)
	b.Write(x[:])
}
func writeU32(b *bytes.Buffer, n uint32) {
	var x [4]byte
	binary.BigEndian.PutUint32(x[:], n)
	b.Write(x[:])
}
func writeBinaryLength(b *bytes.Buffer, n int) {
	if n < 32768 {
		writeU16(b, uint16(n))
	} else {
		writeU32(b, uint32(n)|0x80000000)
	}
}
func writeBinaryShortString(b *bytes.Buffer, s string) error {
	if len(s) > 32767 {
		return fmt.Errorf("xapi: binary string exceeds limit")
	}
	writeU16(b, uint16(len(s)))
	b.WriteString(s)
	return nil
}
