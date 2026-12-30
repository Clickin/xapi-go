package xapi

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/go-xml-experiment/xml/xmltext"
)

// ReadXMLRows decodes parameters into dst and calls visit for each mapped
// row without appending to the dataset slices. row points to the slice element
// type (including Tracked when used) and is valid only during the call.
// Returning an error stops decoding. Later XML errors can follow earlier visits.
func (c *Codec) ReadXMLRows(r io.Reader, dst any, visit func(dataset string, row any) error) error {
	if c.profile.json() || c.profile.ssv() || c.profile.binary() {
		return fmt.Errorf("xapi: ReadXMLRows requires an XML profile")
	}
	if r == nil || visit == nil {
		return fmt.Errorf("xapi: ReadXMLRows requires a reader and visitor")
	}
	return decodeXML(r, dst, c.opts, c.profile, visit)
}

func decodeXML(r io.Reader, dst any, o options, p Profile, visit func(string, any) error) error {
	if o.exactLimits && o.limits.MaxDocumentBytes == 0 {
		return errDocumentLimit
	}
	opts := []xmltext.Options{xmltext.SplitText(true), xmltext.MaxTokenSize(0)}
	if o.compatibility {
		opts = append(opts, xmltext.Permissive(true))
	}
	if !o.strict {
		// The reference reader takes already decoded text, so the declared
		// encoding has no effect. Non-UTF-8 bytes still fail as invalid UTF-8.
		opts = append(opts, xmltext.WithCharsetReader(func(_ string, r io.Reader) (io.Reader, error) { return r, nil }))
	}
	dec := xmltext.NewDecoder(&controlEntityReader{r: &documentReader{r: r, max: o.limits.MaxDocumentBytes}}, opts...)
	v := reflect.ValueOf(dst)
	if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("xapi: destination must be pointer to struct")
	}
	s, e := compileSchema(v.Elem().Type())
	if e != nil {
		return e
	}
	if e = enforceSchemaLimits(s, o); e != nil {
		return e
	}
	var cur *dataset
	seenDatasets := map[string]bool{}
	datasetCount, rowCount := 0, 0
	wireColumnCount := 0
	var row, entry, targetRows reflect.Value
	var original reflect.Value
	rowType := RowNormal
	readingOriginal := false
	var col string
	var text scalarBuffer
	constValues := map[string]string{}
	var wireColumnIDs map[string]string
	constID, constValue := "", ""
	legacyStrict := false
	depth := 0
	declarationSeen := false
	sawColumn := false
	rootSeen := false
	valueFromAttr := false // the current scalar holds a Parameter's value attribute
	var blob *blobAccumulator
	var blobTarget reflect.Value
	var attrBuf []xmltext.Attr
	for {
		t, e := dec.ReadToken()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		switch t.Kind() {
		case xmltext.StartElement:
			q := xmlStartTag{Name: t.Name()}
			attrBuf = attrBuf[:0]
			attrs := map[xmltext.Name]bool{}
			for it := t.Attrs(); it.Next(); {
				name := it.Name()
				if attrs[name] {
					return fmt.Errorf("xapi: duplicate XML attribute %q", name.Local)
				}
				attrs[name] = true
				raw := it.Value()
				var value string
				if q.Name.Local == "Col" && name.Local == "id" {
					value = wireColumnIDs[string(raw)]
				}
				if value == "" {
					value = string(raw)
				}
				attrBuf = append(attrBuf, xmltext.Attr{Name: name, Value: value})
			}
			q.Attr = attrBuf
			depth++
			if limitCountExceeded(depth, o.limits.MaxDepth, o.exactLimits) {
				return fmt.Errorf("xapi: XML depth limit exceeded")
			}
			if o.strict && depth == 1 {
				legacyStrict = q.Name.Space == "" && !declarationSeen
				if !hasAttr(q, "ver") && !hasAttr(q, "version") && !legacyStrict {
					return fmt.Errorf("xapi: XML version attribute is required")
				}
			}
			if depth == 1 {
				if rootSeen || q.Name.Local != "Root" {
					return fmt.Errorf("xapi: XML root must be Root")
				}
				// The root namespace is not checked in any mode, and the version
				// only in strict mode: XPLATFORM/Nexacro peers vary in both.
				if o.strict {
					expectedVersion := "4000"
					if p == XPlatformXML5000 {
						expectedVersion = "5000"
					}
					if ver := attr(q, "ver"); ver != "" && ver != expectedVersion {
						return fmt.Errorf("xapi: unsupported XML version %q", ver)
					}
					if ver := attr(q, "version"); ver != "" && ver != expectedVersion {
						return fmt.Errorf("xapi: unsupported XML version %q", ver)
					}
				}
				rootSeen = true
			}
			if o.strict && depth == 2 && q.Name.Local != "Parameters" && q.Name.Local != "Dataset" {
				return fmt.Errorf("xapi: unexpected XML root child %q", q.Name.Local)
			}
			if o.strict && q.Name.Local == "Datasets" {
				return fmt.Errorf("xapi: Datasets wrapper is not allowed")
			}
			switch q.Name.Local {
			case "Parameter":
				id := attr(q, "id")
				if o.strict && id == "" {
					return fmt.Errorf("xapi: Parameter id is required")
				}
				text.Reset()
				blob = nil
				valueFromAttr = false
				for _, f := range s.params {
					if f.name == id {
						cur = nil
						row = v.Elem()
						col = "@" + id
						if f.typ == "BLOB" {
							blob = &blobAccumulator{max: o.limits.MaxBlobBytes, allowWhitespace: o.base64WS}
							blobTarget = v.Elem().FieldByIndex(f.index)
						}
						if hasAttr(q, "value") {
							valueFromAttr = true
							value := attr(q, "value")
							if blob != nil {
								if e := blob.Write([]byte(value)); e != nil {
									return &PathError{Path: id, Err: e}
								}
							} else {
								if limitBytesExceeded(int64(len(value)), o.limits.MaxScalarBytes, o.exactLimits) {
									return fmt.Errorf("xapi: scalar limit exceeded")
								}
								text.WriteString(value)
							}
						}
					}
				}
			case "Dataset":
				datasetCount++
				if limitCountExceeded(datasetCount, o.limits.MaxDatasets, o.exactLimits) {
					return fmt.Errorf("xapi: dataset limit exceeded")
				}
				id := attr(q, "id")
				if id == "" {
					return fmt.Errorf("xapi: Dataset id is required")
				}
				sawColumn = false
				row = reflect.Value{}
				for i := range s.datasets {
					if s.datasets[i].name == id {
						if seenDatasets[id] && o.strict {
							return fmt.Errorf("xapi: duplicate dataset %q", id)
						}
						cur = &s.datasets[i]
						constValues = map[string]string{}
						wireColumnIDs = map[string]string{}
						targetRows = v.Elem().FieldByIndex(cur.index)
						entry = reflect.New(targetRows.Type().Elem()).Elem()
						wireColumnCount = 0
						seenDatasets[id] = true
					}
				}
			case "Row":
				if cur != nil {
					rowCount++
					if limitCountExceeded(rowCount, o.limits.MaxRows, o.exactLimits) {
						return fmt.Errorf("xapi: row limit exceeded")
					}
					if row.IsValid() {
						return fmt.Errorf("xapi: nested Row in %s", cur.name)
					}
					entry.SetZero()
					row = entry
					if cur.tracked {
						row = entry.Field(1)
					}
					for _, f := range cur.constants {
						if value, ok := constValues[f.name]; ok {
							var e error
							if f.typ == "BLOB" {
								var b []byte
								b, e = decodeBlobString(value, o.limits.MaxBlobBytes, o.base64WS)
								if e == nil {
									e = assignBlobBytes(row.FieldByIndex(f.index), b)
								}
							} else {
								e = assignWithOptions(row.FieldByIndex(f.index), value, f.typ, o.limits.MaxBlobBytes, o)
							}
							if e != nil {
								return e
							}
						}
					}
					rowTypeName := attr(q, "type")
					if o.strict && rowTypeName != "" && !validRowTypeXML(rowTypeName) {
						return fmt.Errorf("xapi: invalid row type %q", rowTypeName)
					}
					rowType = parseRowTypeXML(rowTypeName)
					original = reflect.Value{}
					readingOriginal = false
				}
			case "OrgRow", "Org_Row":
				if cur != nil {
					if q.Name.Local == "Org_Row" && o.strict {
						return fmt.Errorf("xapi: Org_Row is not allowed in strict mode")
					}
					if !row.IsValid() {
						return fmt.Errorf("xapi: OrgRow outside row in %s", cur.name)
					}
					if original.IsValid() && o.strict {
						return fmt.Errorf("xapi: duplicate OrgRow in %s", cur.name)
					}
					original = reflect.New(cur.elem).Elem()
					readingOriginal = true
				}
			case "ConstColumn":
				if cur != nil {
					wireColumnCount++
					if limitCountExceeded(wireColumnCount, o.limits.MaxColumns, o.exactLimits) {
						return fmt.Errorf("xapi: column limit exceeded")
					}
					// Nexacro writes constant columns first; XPLATFORM writes
					// them after the columns.
					if o.strict && sawColumn && p == NexacroXML4000 {
						return fmt.Errorf("xapi: ConstColumn must precede Column")
					}
					constID = attr(q, "id")
					constValue = attr(q, "value")
					if o.strict && constID == "" {
						return fmt.Errorf("xapi: ConstColumn id is required")
					}
					if o.strict && !legacyStrict && strings.EqualFold(attr(q, "type"), "BLOB") && !validXMLBlobEncoding(q, o) {
						return fmt.Errorf("xapi: BLOB encoding must be base64")
					}
					if _, exists := wireColumnIDs[constID]; exists && o.strict {
						return fmt.Errorf("xapi: duplicate ColumnInfo column %q", constID)
					}
					wireColumnIDs[constID] = constID
					if e := validateXMLColumn(cur, attr(q, "id"), attr(q, "type"), o); e != nil {
						return e
					}
				}
			case "Column":
				if cur != nil {
					wireColumnCount++
					if limitCountExceeded(wireColumnCount, o.limits.MaxColumns, o.exactLimits) {
						return fmt.Errorf("xapi: column limit exceeded")
					}
					columnID := attr(q, "id")
					if o.strict && columnID == "" {
						return fmt.Errorf("xapi: Column id is required")
					}
					if o.strict && !legacyStrict && strings.EqualFold(attr(q, "type"), "BLOB") && !validXMLBlobEncoding(q, o) {
						return fmt.Errorf("xapi: BLOB encoding must be base64")
					}
					if _, exists := wireColumnIDs[columnID]; exists && o.strict {
						return fmt.Errorf("xapi: duplicate ColumnInfo column %q", columnID)
					}
					wireColumnIDs[columnID] = columnID
					sawColumn = true
					if e := validateXMLColumn(cur, attr(q, "id"), attr(q, "type"), o); e != nil {
						return e
					}
				}
			case "Col":
				if cur != nil && row.IsValid() { // a Col outside any Row is ignored
					col = attr(q, "id")
					if o.strict && col == "" {
						return fmt.Errorf("xapi: Col id is required")
					}
					if _, exists := wireColumnIDs[col]; !exists {
						return fmt.Errorf("xapi: column %q not found in ColumnInfo of %s", col, cur.name)
					}
					text.Reset()
					blob = nil
					valueFromAttr = false
					if i, ok := cur.lookup[col]; ok && cur.fields[i].typ == "BLOB" {
						blob = &blobAccumulator{max: o.limits.MaxBlobBytes, allowWhitespace: o.base64WS}
						blobTarget = row.FieldByIndex(cur.fields[i].index)
						if readingOriginal {
							blobTarget = original.FieldByIndex(cur.fields[i].index)
						}
					}
				}
			case "ColumnInfo", "Rows":
			default:
				if col == "" { // markup inside a Col keeps the text around it
					text.Reset()
				}
			}
		case xmltext.Text, xmltext.CData:
			q := t.Text()
			if o.strict && !rootSeen && !declarationSeen && len(q) > 0 {
				return fmt.Errorf("xapi: XML content precedes declaration")
			}
			if col != "" {
				if valueFromAttr && len(q) > 0 { // body text wins over the value attribute
					valueFromAttr = false
					text.Reset()
					if blob != nil {
						blob = &blobAccumulator{max: o.limits.MaxBlobBytes, allowWhitespace: o.base64WS}
					}
				}
				if blob != nil {
					if e := blob.Write(q); e != nil {
						return e
					}
				} else {
					if bytes.Contains(q, []byte("\xee\x80")) {
						text.WriteString(decodeControlMarkers(string(q)))
					} else {
						text.Write(q)
					}
				}
				if limitBytesExceeded(int64(text.Len()), o.limits.MaxScalarBytes, o.exactLimits) {
					return fmt.Errorf("xapi: scalar limit exceeded")
				}
			}
		case xmltext.Directive:
			d := strings.ToUpper(string(t.Text()))
			if strings.Contains(d, "DOCTYPE") || strings.Contains(d, "ENTITY") {
				return fmt.Errorf("xapi: DTD and external entities are not allowed")
			}
		case xmltext.ProcInst:
			if strings.EqualFold(t.Name().Local, "xml") {
				declarationSeen = true
				inst := strings.ToLower(string(t.Text()))
				if o.strict && strings.Contains(inst, "encoding") && !strings.Contains(inst, "utf-8") {
					return fmt.Errorf("xapi: XML declaration is not UTF-8")
				}
			}
		case xmltext.EndElement:
			switch t.Name().Local {
			case "Parameter":
				if blob != nil {
					b, e := blob.Close()
					if e != nil {
						return &PathError{Path: strings.TrimPrefix(col, "@"), Err: e}
					}
					if e = assignBlobBytes(blobTarget, b); e != nil {
						return e
					}
					blob = nil
					col = ""
					break
				}
				if strings.HasPrefix(col, "@") {
					id := strings.TrimPrefix(col, "@")
					for _, f := range s.params {
						if f.name == id {
							if e := assignWithOptions(v.Elem().FieldByIndex(f.index), text.String(), f.typ, o.limits.MaxBlobBytes, o); e != nil {
								return &PathError{Path: id, Err: e}
							}
						}
					}
				}
				col = ""
			case "Col":
				if cur != nil {
					if blob != nil {
						b, e := blob.Close()
						if e != nil {
							return &PathError{Path: cur.name + "." + col, Err: e}
						}
						if e = assignBlobBytes(blobTarget, b); e != nil {
							return e
						}
						blob = nil
						col = ""
						break
					}
					if i, ok := cur.lookup[col]; ok {
						f := cur.fields[i]
						target := row
						if readingOriginal {
							target = original
						}
						if e := assignWithOptions(target.FieldByIndex(f.index), text.String(), f.typ, o.limits.MaxBlobBytes, o); e != nil {
							return &PathError{Path: cur.name + "." + col, Err: e}
						}
					}
					if o.unknown == ErrorUnknownColumns {
						if _, ok := cur.lookup[col]; !ok {
							return &PathError{Path: cur.name + "." + col, Err: fmt.Errorf("unknown column")}
						}
					}
				}
				col = ""
			case "Row":
				if cur != nil {
					if !row.IsValid() {
						return fmt.Errorf("xapi: missing Row in %s", cur.name)
					}
					if cur.tracked {
						if rowType == RowUpdate && !original.IsValid() && o.strict {
							return fmt.Errorf("xapi: update row missing original in %s", cur.name)
						}
						if rowType != RowUpdate && original.IsValid() && o.strict {
							return fmt.Errorf("xapi: original row requires update in %s", cur.name)
						}
					} else if rowType != RowNormal && cur.rowTypeIndex == nil && o.strict {
						return fmt.Errorf("xapi: row status %s requires Tracked dataset", cur.name)
					}
					if cur.rowTypeIndex != nil {
						row.FieldByIndex(cur.rowTypeIndex).SetUint(uint64(rowType))
					}
					if !cur.tracked && cur.orgRowIndex != nil && original.IsValid() {
						row.FieldByIndex(cur.orgRowIndex).Set(original.Addr())
					}
					if cur.tracked {
						entry.Field(0).SetUint(uint64(rowType))
						if rowType == RowUpdate && original.IsValid() {
							entry.FieldByName("Original").Set(original.Addr())
						}
					}
					if visit != nil {
						if err := visit(cur.name, entry.Addr().Interface()); err != nil {
							return err
						}
					} else {
						appendReflect(targetRows, entry)
					}
					row = reflect.Value{}
				}
			case "ConstColumn":
				if constID != "" {
					constValues[constID] = constValue
					constID = ""
					constValue = ""
				}
			case "OrgRow", "Org_Row":
				readingOriginal = false
			case "Dataset":
				cur = nil
			}
			depth--
		}
	}
	if o.strict && !declarationSeen && !legacyStrict {
		return fmt.Errorf("xapi: XML declaration is required")
	}
	if !rootSeen {
		return fmt.Errorf("xapi: XML root is missing")
	}
	if o.missing == ErrorMissingDatasets {
		for _, d := range s.datasets {
			if !seenDatasets[d.name] {
				return fmt.Errorf("xapi: missing dataset %q", d.name)
			}
		}
	}
	return nil
}

func hasField(fs []field, name string) bool {
	for _, f := range fs {
		if f.name == name {
			return true
		}
	}
	return false
}

// validXMLBlobEncoding accepts encrypt="base64", which the drivers write, and
// the enc="base64" spelling.
func validXMLBlobEncoding(s xmlStartTag, _ options) bool {
	encoding := attr(s, "enc")
	if encoding == "" {
		encoding = attr(s, "encrypt")
	}
	return strings.EqualFold(encoding, "base64")
}
func validateXMLColumn(d *dataset, id, typ string, o options) error {
	wire := map[string]string{id: typ}
	return validateWireColumns(d, wire, o)
}
func rowTypeXML(t RowType) string {
	switch t {
	case RowInsert:
		return "insert"
	case RowUpdate:
		return "update"
	case RowDelete:
		return "delete"
	default:
		return ""
	}
}

func parseRowTypeXML(s string) RowType {
	switch strings.ToLower(s) {
	case "insert":
		return RowInsert
	case "update":
		return RowUpdate
	case "delete":
		return RowDelete
	default:
		return RowNormal
	}
}
func validRowTypeXML(s string) bool {
	switch strings.ToLower(s) {
	case "normal", "insert", "update", "delete":
		return true
	default:
		return false
	}
}

// XML 1.0 rejects these references before exposing them as tokens. The reader
// changes only numeric references to private markers; escaped ampersands are
// consequently left as the literal text "&#1;".
type controlEntityReader struct {
	r           io.Reader
	raw         [8 * 1024]byte
	buf, carry  []byte
	done, cdata bool
}

func (r *controlEntityReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(r.buf) == 0 && !r.done {
		k := copy(r.raw[:], r.carry)
		n, err := r.r.Read(r.raw[k:])
		if err != nil && err != io.EOF {
			return 0, err
		}
		r.done = err == io.EOF
		r.transform(r.raw[:k+n])
	}
	if len(r.buf) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// Every replacement shrinks the input, so unread bytes can share the buffer.
// Keep incomplete delimiters and references for the next read.
func (r *controlEntityReader) transform(in []byte) {
	const start, end = "<![CDATA[", "]]>"
	out := in[:0]
	for len(in) > 0 {
		marker := start
		if r.cdata {
			marker = end
		}
		i := bytes.Index(in, []byte(marker))
		n := i
		if i < 0 {
			n = len(in)
			if !r.done {
				for k := min(n, len(marker)-1); k > 0; k-- {
					if bytes.Equal(in[n-k:], []byte(marker[:k])) {
						n -= k
						break
					}
				}
			}
		}
		if !r.cdata {
			for n > 0 {
				j := bytes.IndexByte(in[:n], '&')
				if j < 0 {
					break
				}
				out = append(out, in[:j]...)
				in = in[j:]
				n -= j
				if n == 1 || in[1] == '#' {
					semi := bytes.IndexByte(in[:min(n, 16)], ';')
					if semi < 0 && n < 16 && i < 0 && !r.done {
						r.buf, r.carry = out, in
						return
					}
					if semi >= 3 {
						if v, ok := parseControlRef(in[2:semi]); ok && v > 0 && v < 32 && v != 9 && v != 10 && v != 13 {
							out = append(out, controlMarker(v)...)
							in = in[semi+1:]
							n -= semi + 1
							continue
						}
					}
				}
				out = append(out, '&')
				in = in[1:]
				n--
			}
		}
		if i >= 0 {
			n += len(marker)
			r.cdata = !r.cdata
		}
		out = append(out, in[:n]...)
		in = in[n:]
		if i < 0 {
			break
		}
	}
	r.buf, r.carry = out, in
}

func parseControlRef(s []byte) (int, bool) {
	base := 10
	if len(s) >= 2 && (s[0] == 'x' || s[0] == 'X') {
		base = 16
		s = s[1:]
	}
	if len(s) == 0 {
		return 0, false
	}
	n := 0
	for _, c := range s {
		v := -1
		switch {
		case c >= '0' && c <= '9':
			v = int(c - '0')
		case base == 16 && c >= 'a' && c <= 'f':
			v = int(c-'a') + 10
		case base == 16 && c >= 'A' && c <= 'F':
			v = int(c-'A') + 10
		}
		if v < 0 || v >= base {
			return 0, false
		}
		n = n*base + v
		if n > 0x10ffff {
			return 0, false
		}
	}
	return n, true
}
func controlMarker(n int) string { return string(rune(0xE000 + n)) }
func decodeControlMarkers(s string) string {
	if !strings.Contains(s, "\xee\x80") {
		return s
	}
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r >= 0xE001 && r <= 0xE01F {
			n := int(r - 0xE000)
			if n != 9 && n != 10 && n != 13 {
				out = append(out, rune(n))
				continue
			}
		}
		out = append(out, r)
	}
	return string(out)
}
func attr(s xmlStartTag, k string) string {
	for _, a := range s.Attr {
		if a.Name.Local == k {
			return decodeControlMarkers(a.Value)
		}
	}
	return ""
}

func hasAttr(s xmlStartTag, k string) bool {
	for _, a := range s.Attr {
		if a.Name.Local == k {
			return true
		}
	}
	return false
}

// xmlStartTag is a start element copied out of a decoder's token.
type xmlStartTag struct {
	Name xmltext.Name
	Attr []xmltext.Attr
}
