package xapi

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"io"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	driver "github.com/Clickin/xapi-go/internal/conformance/codec"
)

// encodeXML writes the document in the original drivers' layout: a UTF-8
// declaration, tab indentation, one element per line, the drivers' escaping
// and default column sizes. Rows are written as the drivers write them for
// saveType ALL: row types are kept, an updated row carries its original row
// (an empty one when it has none), and deleted rows come last.
func encodeXML(w io.Writer, src any, o options, p Profile) error {
	v := reflect.ValueOf(src)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	s, e := compileSchema(v.Type())
	if e != nil {
		return e
	}
	if e = enforceSchemaLimits(s, o); e != nil {
		return e
	}
	if e = enforceValueLimits(v, s, o); e != nil {
		return e
	}
	x := &driverXMLWriter{w: bufio.NewWriter(w), xp: p == XPlatformXML5000 || p == XPlatformXML4000, o: o}
	x.raw(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	x.raw(`<Root xmlns="`)
	x.text(p.namespace())
	x.raw(`"`)
	if version := xmlRootVersion(p); version != "" {
		name := "ver"
		if o.xmlVersionAttr != "" {
			name = o.xmlVersionAttr
		}
		x.raw(" " + name + `="` + version + `"`)
	} else if o.xmlVersionAttr != "" {
		x.raw(" " + o.xmlVersionAttr + `="4000"`)
	}
	x.raw(">\n")
	present := func(f *field) bool { return !f.plan.absent(v.FieldByIndex(f.index), f.optional) }
	anyParam := false
	for i := range s.params {
		if present(&s.params[i]) {
			anyParam = true
			break
		}
	}
	if !anyParam {
		x.raw("\t<Parameters/>\n")
	} else {
		x.raw("\t<Parameters>\n")
		for i := range s.params {
			if f := &s.params[i]; present(f) {
				x.parameter(f, v.FieldByIndex(f.index))
			}
		}
		x.raw("\t</Parameters>\n")
	}
	for i := range s.datasets {
		d := &s.datasets[i]
		x.dataset(d, v.FieldByIndex(d.index), p == NexacroXML4000)
	}
	x.raw("</Root>\n")
	if x.err != nil {
		return x.err
	}
	return x.w.Flush()
}

func xmlRootVersion(p Profile) string {
	switch p {
	case XPlatformXML5000:
		return "5000"
	case XPlatformXML4000:
		return "4000"
	default:
		return ""
	}
}

type driverXMLWriter struct {
	w   *bufio.Writer
	xp  bool
	o   options
	err error
}

func (x *driverXMLWriter) raw(s string) {
	if x.err == nil {
		_, x.err = x.w.WriteString(s)
	}
}

// text writes s escaped as driver.EscapeXML escapes it. Text that is valid
// UTF-8 and has no character the profile rejects is escaped straight into the
// output, a run of plain bytes at a time; anything else goes through
// driver.EscapeXML, which also reports the errors.
func (x *driverXMLWriter) text(s string) {
	if x.err != nil {
		return
	}
	if !utf8.ValidString(s) || !x.xp && hasRejectedControl(s) {
		escaped, err := driver.EscapeXML(s, x.xp)
		if err != nil {
			x.err = err
			return
		}
		x.raw(escaped)
		return
	}
	start := 0
	for i := 0; i < len(s); i++ {
		var ref string
		switch c := s[i]; c {
		case '&':
			ref = "&amp;"
		case '<':
			ref = "&lt;"
		case '>':
			ref = "&gt;"
		case '"':
			ref = "&quot;"
		case '\'':
			ref = "&apos;"
		case ' ':
			if !x.xp {
				continue
			}
			ref = "&#32;"
		default:
			// Nexacro writes tab, LF and CR as they are; XPLATFORM writes
			// every control character as a reference.
			if c >= 0x20 || !x.xp {
				continue
			}
			ref = controlRefs[c]
		}
		x.raw(s[start:i])
		x.raw(ref)
		start = i + 1
	}
	x.raw(s[start:])
}

// name writes a field's id, escaped once at schema compilation when it could be.
func (x *driverXMLWriter) name(f *field) {
	i := 1
	if x.xp {
		i = 0
	}
	if f.plan.xmlNameOK[i] {
		x.raw(f.plan.xmlName[i])
		return
	}
	x.text(f.name)
}

// controlRefs are the decimal references XPLATFORM writes for U+0000..U+001F.
var controlRefs = func() (refs [0x20]string) {
	for c := range refs {
		refs[c] = "&#" + strconv.Itoa(c) + ";"
	}
	return
}()

// hasRejectedControl reports a control character that only XPLATFORM can
// write: anything below U+0020 but tab, LF and CR.
func hasRejectedControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			return true
		}
	}
	return false
}

func (x *driverXMLWriter) fail(err error) {
	if x.err == nil {
		x.err = err
	}
}

// xmlCell is a field value ready to write: its canonical state, its lexical,
// and for BLOB the source to stream.
type xmlCell struct {
	state, lexical string
	blob           reflect.Value
}

func (c xmlCell) absent() bool { return c.state == "missing" || c.state == "null" }

func xmlFieldCell(val reflect.Value, f *field) (xmlCell, error) {
	typ := f.typ
	if f.plan.absent(val, f.optional) {
		return xmlCell{state: "missing"}, nil
	}
	reached := false // val is the scalar the plan describes
	if unwrapped, missing, null := f.plan.state(val); null {
		return xmlCell{state: "null"}, nil
	} else if !missing && unwrapped.IsValid() {
		val, reached = unwrapped, f.plan.compiled
	} else if val.Kind() == reflect.Pointer {
		val = reflect.Zero(val.Type().Elem())
	}
	if typ == "BLOB" {
		switch b := val.Interface().(type) {
		case []byte:
			if len(b) == 0 {
				return xmlCell{state: "empty"}, nil
			}
			return xmlCell{state: "value", blob: val}, nil
		case BlobSource:
			if b == nil {
				return xmlCell{state: "null"}, nil
			}
			return xmlCell{state: "value", blob: val}, nil
		default:
			return xmlCell{}, &TypeError{Want: "[]byte or BlobSource", Got: typeName(val.Interface())}
		}
	}
	var lexical string
	var err error
	if reached {
		lexical, err = f.plan.encode(val, typ)
	} else {
		lexical, err = encodeScalarValue(val, typ)
	}
	if err != nil {
		return xmlCell{}, err
	}
	if lexical == "" {
		return xmlCell{state: "empty"}, nil
	}
	var state string
	if f.plan.compiled {
		state, lexical = driver.NormalizeUpperScalar(f.plan.normType, "value", lexical)
	} else {
		state, lexical = driver.NormalizeScalar(typ, "value", lexical)
	}
	return xmlCell{state: state, lexical: lexical}, nil
}

func (x *driverXMLWriter) blob(c xmlCell) {
	if x.err != nil || !c.blob.IsValid() {
		return
	}
	var r io.ReadCloser
	switch v := c.blob.Interface().(type) {
	case []byte:
		r = io.NopCloser(bytes.NewReader(v))
	case BlobSource:
		var err error
		if r, err = v.Open(); err != nil {
			x.fail(err)
			return
		}
	}
	enc := base64.NewEncoder(base64.StdEncoding, x.w)
	_, copyErr := io.Copy(enc, r)
	closeErr := enc.Close()
	readCloseErr := r.Close()
	for _, err := range []error{copyErr, closeErr, readCloseErr} {
		if err != nil {
			x.fail(err)
			return
		}
	}
}

func (x *driverXMLWriter) parameter(f *field, val reflect.Value) {
	cell, err := xmlFieldCell(val, f)
	if err != nil {
		x.fail(err)
		return
	}
	x.raw("\t\t<Parameter id=\"")
	x.text(f.name)
	x.raw(`" type="`)
	x.text(driver.WireType(f.typ))
	x.raw(`"`)
	if f.typ == "BLOB" {
		if cell.absent() {
			x.raw("/>\n")
			return
		}
		x.raw(` encrypt="base64">`)
		x.blob(cell)
		x.raw("</Parameter>\n")
		return
	}
	text, ok := driver.ParameterText(f.typ, cell.state, cell.lexical)
	if !ok {
		x.raw("/>\n")
		return
	}
	if x.o.xmlParamValueAttr {
		x.raw(` value="`)
		x.text(text)
		x.raw("\"/>\n")
		return
	}
	x.raw(">")
	x.text(text)
	x.raw("</Parameter>\n")
}

func xmlColumnSize(f *field) string {
	if f.size > 0 {
		return strconv.Itoa(f.size)
	}
	return driver.DefaultWireSize(f.typ)
}

func (x *driverXMLWriter) dataset(d *dataset, rows reflect.Value, constantsFirst bool) {
	x.raw("\t<Dataset id=\"")
	x.text(d.name)
	x.raw("\">\n\t\t<ColumnInfo>\n")
	columns, constants := d.columns, d.constants
	if constantsFirst {
		x.constants(d, constants)
		x.columns(columns)
	} else {
		x.columns(columns)
		x.constants(d, constants)
	}
	x.raw("\t\t</ColumnInfo>\n\t\t<Rows>\n")
	var deleted []reflect.Value
	for i := 0; i < rows.Len(); i++ {
		rowType, current, original := xmlRowParts(d, rows.Index(i))
		if rowType == RowDelete {
			deleted = append(deleted, current)
			continue
		}
		x.row(columns, rowType, current, original)
	}
	for _, row := range deleted {
		x.row(columns, RowDelete, row, reflect.Value{})
	}
	x.raw("\t\t</Rows>\n\t</Dataset>\n")
}

func (x *driverXMLWriter) columns(columns []field) {
	for i := range columns {
		f := &columns[i]
		x.raw("\t\t\t<Column id=\"")
		x.text(f.name)
		x.raw(`" type="`)
		x.text(driver.WireType(f.typ))
		x.raw(`" size="`)
		x.text(xmlColumnSize(f))
		x.raw(`"`)
		if f.typ == "BLOB" {
			x.raw(` encrypt="base64"`)
		}
		x.raw("/>\n")
	}
}

func (x *driverXMLWriter) constants(d *dataset, constants []field) {
	for i := range constants {
		f := &constants[i]
		cell := xmlCell{state: "value", lexical: f.constValue}
		if !f.hasConstValue {
			var err error
			cell, err = xmlFieldCell(reflect.New(d.elem).Elem().FieldByIndex(f.index), f)
			if err != nil {
				x.fail(err)
				return
			}
		}
		if cell.state == "missing" {
			cell.state = "null"
		}
		if f.typ != "BLOB" {
			cell.state, cell.lexical = driver.NormalizeConstScalar(f.typ, cell.state, cell.lexical)
		}
		x.raw("\t\t\t<ConstColumn id=\"")
		x.text(f.name)
		x.raw(`" type="`)
		x.text(driver.WireType(f.typ))
		x.raw(`" size="`)
		x.text(xmlColumnSize(f))
		x.raw(`"`)
		if cell.absent() {
			x.raw("/>\n")
			continue
		}
		if f.typ == "BLOB" {
			x.raw(` encrypt="base64" value="`)
			if cell.blob.IsValid() {
				x.blob(cell)
			} else {
				x.text(cell.lexical)
			}
			x.raw("\"></ConstColumn>\n")
			continue
		}
		x.raw(` value="`)
		x.text(cell.lexical)
		x.raw("\"/>\n")
	}
}

// xmlRowParts returns a row's type, its current values and its original row
// (invalid when there is none).
func xmlRowParts(d *dataset, rv reflect.Value) (RowType, reflect.Value, reflect.Value) {
	if rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	var original reflect.Value
	rowType := RowNormal
	if d.tracked {
		rowType = RowType(rv.Field(0).Uint())
		original = rv.FieldByName("Original")
		rv = rv.Field(1)
	} else if d.rowTypeIndex != nil {
		rowType = RowType(rv.FieldByIndex(d.rowTypeIndex).Uint())
		if d.orgRowIndex != nil {
			original = rv.FieldByIndex(d.orgRowIndex)
		}
	}
	if original.IsValid() && (rowType != RowUpdate || original.IsNil()) {
		original = reflect.Value{}
	}
	if original.IsValid() {
		original = original.Elem()
	}
	return rowType, rv, original
}

func (x *driverXMLWriter) row(columns []field, rowType RowType, current, original reflect.Value) {
	x.raw("\t\t\t<Row")
	if rowType != RowNormal {
		x.raw(` type="` + rowTypeXML(rowType) + `"`)
	}
	x.raw(">\n")
	for i := range columns {
		if err := x.cell(&columns[i], current, original, "\t\t\t\t", false); err != nil {
			x.fail(err)
			return
		}
	}
	if rowType == RowUpdate {
		x.raw("\t\t\t\t<OrgRow>\n")
		if original.IsValid() {
			for i := range columns {
				if err := x.cell(&columns[i], original, reflect.Value{}, "\t\t\t\t\t", true); err != nil {
					x.fail(err)
					return
				}
			}
		}
		x.raw("\t\t\t\t</OrgRow>\n")
	}
	x.raw("\t\t\t</Row>\n")
}

func (x *driverXMLWriter) cell(f *field, row, original reflect.Value, indent string, saved bool) error {
	val := row.FieldByIndex(f.index)
	var cell xmlCell
	if !f.plan.xmlInt {
		var err error
		cell, err = xmlFieldCell(val, f)
		// An updated row starts as a copy of its original row.
		if cell.state == "missing" && original.IsValid() {
			cell, err = xmlFieldCell(original.FieldByIndex(f.index), f)
		}
		if err != nil {
			return err
		}
		if cell.absent() {
			// The drivers hold an unset BOOLEAN as false and write it as 0; a
			// saved row they never filled has no cells.
			if saved || !strings.EqualFold(f.typ, "BOOLEAN") {
				return nil
			}
			cell = xmlCell{state: "value", lexical: "0"}
		}
	}
	x.raw(indent)
	x.raw(`<Col id="`)
	x.name(f)
	x.raw(`">`)
	if f.plan.xmlInt {
		if x.err == nil {
			_, x.err = x.w.Write(strconv.AppendInt(x.w.AvailableBuffer(), val.Int(), 10))
		}
	} else if cell.blob.IsValid() {
		x.blob(cell)
	} else {
		x.text(cell.lexical)
	}
	x.raw("</Col>\n")
	return nil
}
