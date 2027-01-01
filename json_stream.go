package xapi

import (
	"bufio"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// jsonStream reads a bounded slice or a buffered reader with a running byte count.
// Unlike encoding/json.Decoder.Token, it can consume a JSON string one decoded
// byte at a time and feed base64 directly into the destination accumulator.
type jsonStream struct {
	r     *bufio.Reader
	data  []byte
	n     int64
	max   int64
	chunk []byte
	text  scalarBuffer
}

func (s *jsonStream) readByte() (byte, error) {
	if s.r == nil {
		if len(s.data) == 0 {
			return 0, io.EOF
		}
		b := s.data[0]
		s.data = s.data[1:]
		return b, nil
	}
	b, err := s.r.ReadByte()
	if err != nil {
		return 0, err
	}
	if s.max > 0 && s.n >= s.max {
		return 0, errDocumentLimit
	}
	s.n++
	return b, nil
}

func (s *jsonStream) peekByte() (byte, error) {
	if s.r == nil {
		if len(s.data) == 0 {
			return 0, io.EOF
		}
		return s.data[0], nil
	}
	if s.max > 0 && s.n >= s.max {
		return s.readByte()
	}
	b, err := s.r.Peek(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (s *jsonStream) skipSpace() error {
	for {
		b, err := s.peekByte()
		if err != nil {
			return err
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return nil
		}
		if _, err := s.readByte(); err != nil {
			return err
		}
	}
}

func (s *jsonStream) expect(want byte) error {
	if err := s.skipSpace(); err != nil {
		return err
	}
	b, err := s.readByte()
	if err != nil {
		return err
	}
	if b != want {
		return fmt.Errorf("xapi: expected JSON %q, got %q", want, b)
	}
	return nil
}

func (s *jsonStream) readStringBytes(put func([]byte) error) error {
	return s.readStringBytesMode(put, true, 256)
}

func (s *jsonStream) readStringBytesUnchecked(put func([]byte) error) error {
	return s.readStringBytesMode(put, false, 32<<10)
}

func (s *jsonStream) copyStringRun(dst []byte) int {
	src := s.data
	if s.r != nil {
		// Leave the first byte over the limit (or EOF) to readByte.
		n := s.r.Buffered()
		if s.max > 0 {
			n = int(min(int64(n), s.max-s.n))
		}
		src, _ = s.r.Peek(n)
	}
	n := 0
	for _, c := range src[:min(len(src), len(dst))] {
		if c == '"' || c == '\\' || c < 0x20 {
			break
		}
		n++
	}
	if n > 0 {
		copy(dst, src[:n])
		if s.r == nil {
			s.data = s.data[n:]
		} else {
			s.r.Discard(n)
			s.n += int64(n)
		}
	}
	return n
}

func (s *jsonStream) readStringBytesMode(put func([]byte) error, validateUTF8 bool, chunkSize int) error {
	if err := s.expect('"'); err != nil {
		return err
	}
	if cap(s.chunk) < chunkSize {
		s.chunk = make([]byte, chunkSize)
	}
	chunk := s.chunk[:chunkSize]
	used := 0
	var utf8Pending []byte
	flush := func() error {
		if !validateUTF8 {
			if used > 0 {
				if err := put(chunk[:used]); err != nil {
					return err
				}
			}
			used = 0
			return nil
		}
		if used == 0 && len(utf8Pending) == 0 {
			return nil
		}
		data := chunk[:used]
		if len(utf8Pending) > 0 {
			data = append(utf8Pending, data...)
			utf8Pending = nil
		}
		complete := len(data)
		for i := 0; i < len(data); {
			if !utf8.FullRune(data[i:]) {
				complete = i
				utf8Pending = append(utf8Pending, data[i:]...)
				break
			}
			r, n := utf8.DecodeRune(data[i:])
			if r == utf8.RuneError && n == 1 {
				return fmt.Errorf("xapi: invalid UTF-8 in JSON string")
			}
			i += n
		}
		if complete > 0 {
			if err := put(data[:complete]); err != nil {
				return err
			}
		}
		used = 0
		return nil
	}
	emit := func(c byte) error {
		chunk[used] = c
		used++
		if used == len(chunk) {
			return flush()
		}
		return nil
	}
	for {
		if !validateUTF8 {
			used += s.copyStringRun(chunk[used:])
			if used == len(chunk) {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		b, err := s.readByte()
		if err != nil {
			return err
		}
		switch b {
		case '"':
			if err := flush(); err != nil {
				return err
			}
			if len(utf8Pending) > 0 {
				return fmt.Errorf("xapi: incomplete UTF-8 in JSON string")
			}
			return nil
		case '\\':
			r, err := s.readEscape()
			if err != nil {
				return err
			}
			var encoded [utf8.UTFMax]byte
			n := utf8.EncodeRune(encoded[:], r)
			for _, c := range encoded[:n] {
				if err := emit(c); err != nil {
					return err
				}
			}
		default:
			if b < 0x20 {
				return fmt.Errorf("xapi: unescaped JSON control byte")
			}
			if err := emit(b); err != nil {
				return err
			}
		}
	}
}

func (s *jsonStream) readEscape() (rune, error) {
	b, err := s.readByte()
	if err != nil {
		return 0, err
	}
	switch b {
	case '"', '\\', '/':
		return rune(b), nil
	case 'b':
		return '\b', nil
	case 'f':
		return '\f', nil
	case 'n':
		return '\n', nil
	case 'r':
		return '\r', nil
	case 't':
		return '\t', nil
	case 'u':
		first, err := s.readHex4()
		if err != nil {
			return 0, err
		}
		if utf16.IsSurrogate(rune(first)) {
			if first < 0xD800 || first > 0xDBFF {
				return utf8.RuneError, nil
			}
			if b, err := s.readByte(); err != nil || b != '\\' {
				if err != nil {
					return 0, err
				}
				return 0, fmt.Errorf("xapi: invalid JSON surrogate escape")
			}
			if b, err := s.readByte(); err != nil || b != 'u' {
				if err != nil {
					return 0, err
				}
				return 0, fmt.Errorf("xapi: invalid JSON surrogate escape")
			}
			second, err := s.readHex4()
			if err != nil {
				return 0, err
			}
			return utf16.DecodeRune(rune(first), rune(second)), nil
		}
		return rune(first), nil
	default:
		return 0, fmt.Errorf("xapi: invalid JSON escape %q", b)
	}
}

func (s *jsonStream) readHex4() (uint16, error) {
	var n uint16
	for i := 0; i < 4; i++ {
		b, err := s.readByte()
		if err != nil {
			return 0, err
		}
		v := byte(0xff)
		switch {
		case b >= '0' && b <= '9':
			v = b - '0'
		case b >= 'a' && b <= 'f':
			v = b - 'a' + 10
		case b >= 'A' && b <= 'F':
			v = b - 'A' + 10
		}
		if v == 0xff {
			return 0, fmt.Errorf("xapi: invalid JSON unicode escape")
		}
		n = n*16 + uint16(v)
	}
	return n, nil
}

func (s *jsonStream) readString(max int64, names *dataset) (string, error) {
	s.text.Reset()
	// Copy complete, unescaped strings once. Split or invalid input uses the
	// chunk decoder, which also preserves the first error at a limit boundary.
	data := s.data
	if s.r != nil {
		data, _ = s.r.Peek(s.r.Buffered())
		if s.max > 0 && int64(len(data)) > s.max-s.n {
			data = data[:s.max-s.n]
		}
	}
	if len(data) > 1 && data[0] == '"' {
		for i := 1; i < len(data) && int64(i-1) <= max; i++ {
			c := data[i]
			if c < 0x20 || c == '\\' {
				break
			}
			if c == '"' {
				if !utf8.Valid(data[1:i]) {
					break
				}
				value := s.plainString(data[1:i], names)
				if s.r != nil {
					_, _ = s.r.Discard(i + 1)
					s.n += int64(i + 1)
				} else {
					s.data = data[i+1:]
				}
				return value, nil
			}
		}
	}
	err := s.readStringBytes(func(p []byte) error {
		if int64(s.text.Len()+len(p)) > max {
			return fmt.Errorf("xapi: scalar limit exceeded")
		}
		s.text.Write(p)
		return nil
	})
	if err != nil {
		return "", err
	}
	return s.text.String(), nil
}

// Reuse immutable schema names rather than retaining repeated keys with DTO values.
func (s *jsonStream) plainString(data []byte, names *dataset) string {
	if len(data) <= 1 {
		return string(data)
	}
	if names != nil {
		if string(data) == "_RowType_" {
			return "_RowType_"
		}
		if i, ok := names.lookup[string(data)]; ok {
			return names.fields[i].name
		}
	}
	s.text.Write(data)
	return s.text.String()
}

type streamScalar struct {
	text string
	null bool
}

func (s *jsonStream) scalar(max int64) (streamScalar, error) {
	if err := s.skipSpace(); err != nil {
		return streamScalar{}, err
	}
	b, err := s.peekByte()
	if err != nil {
		return streamScalar{}, err
	}
	if b == '"' {
		v, err := s.readString(max, nil)
		return streamScalar{text: v}, err
	}
	var want string
	switch b {
	case 'n':
		want = "null"
	case 't':
		want = "true"
	case 'f':
		want = "false"
	default:
		if b != '-' && (b < '0' || b > '9') {
			return streamScalar{}, fmt.Errorf("xapi: JSON value must be scalar")
		}
		out, err := s.number(max)
		return streamScalar{text: out}, err
	}
	for i := 0; i < len(want); i++ {
		b, err := s.readByte()
		if err != nil {
			return streamScalar{}, err
		}
		if b != want[i] {
			return streamScalar{}, fmt.Errorf("xapi: invalid JSON literal")
		}
	}
	if want == "null" {
		return streamScalar{null: true}, nil
	}
	return streamScalar{text: want}, nil
}

func (s *jsonStream) number(max int64) (string, error) {
	out := &s.text
	out.Reset()
	read := func() (byte, error) {
		b, err := s.readByte()
		if err == nil {
			if max > 0 && int64(out.Len()+1) > max {
				return 0, fmt.Errorf("xapi: scalar limit exceeded")
			}
			out.WriteByte(b)
		}
		return b, err
	}
	peek := func() (byte, error) { return s.peekByte() }

	if b, _ := peek(); b == '-' {
		if _, err := read(); err != nil {
			return "", err
		}
	}
	b, err := peek()
	if err != nil {
		return "", fmt.Errorf("xapi: invalid JSON number")
	}
	switch {
	case b == '0':
		if _, err := read(); err != nil {
			return "", err
		}
		if next, err := peek(); err == nil && next >= '0' && next <= '9' {
			return "", fmt.Errorf("xapi: invalid JSON number")
		}
	case b >= '1' && b <= '9':
		for {
			next, err := peek()
			if err != nil || next < '0' || next > '9' {
				break
			}
			if _, err := read(); err != nil {
				return "", err
			}
		}
	default:
		return "", fmt.Errorf("xapi: invalid JSON number")
	}
	if next, err := peek(); err == nil && next == '.' {
		if _, err := read(); err != nil {
			return "", err
		}
		next, err := peek()
		if err != nil || next < '0' || next > '9' {
			return "", fmt.Errorf("xapi: invalid JSON number")
		}
		for {
			next, err := peek()
			if err != nil || next < '0' || next > '9' {
				break
			}
			if _, err := read(); err != nil {
				return "", err
			}
		}
	}
	if next, err := peek(); err == nil && (next == 'e' || next == 'E') {
		if _, err := read(); err != nil {
			return "", err
		}
		if next, err := peek(); err == nil && (next == '+' || next == '-') {
			if _, err := read(); err != nil {
				return "", err
			}
		}
		next, err := peek()
		if err != nil || next < '0' || next > '9' {
			return "", fmt.Errorf("xapi: invalid JSON number")
		}
		for {
			next, err := peek()
			if err != nil || next < '0' || next > '9' {
				break
			}
			if _, err := read(); err != nil {
				return "", err
			}
		}
	}
	next, err := peek()
	if err != nil && err != io.EOF {
		return "", err
	}
	if err == nil && !strings.ContainsRune(" \t\r\n,]}", rune(next)) {
		return "", fmt.Errorf("xapi: invalid JSON number")
	}
	return out.String(), nil
}

func (s *jsonStream) skipValue(depth, maxDepth int) error {
	if maxDepth > 0 && depth > maxDepth {
		return fmt.Errorf("xapi: JSON depth limit exceeded")
	}
	if err := s.skipSpace(); err != nil {
		return err
	}
	b, err := s.peekByte()
	if err != nil {
		return err
	}
	switch b {
	case '"':
		return s.readStringBytes(func([]byte) error { return nil })
	case '{':
		if err = s.expect('{'); err != nil {
			return err
		}
		if err = s.skipSpace(); err != nil {
			return err
		}
		if b, _ = s.peekByte(); b == '}' {
			_, err = s.readByte()
			return err
		}
		for {
			if err = s.readStringBytes(func([]byte) error { return nil }); err != nil {
				return err
			}
			if err = s.expect(':'); err != nil {
				return err
			}
			if err = s.skipValue(depth+1, maxDepth); err != nil {
				return err
			}
			if err = s.skipSpace(); err != nil {
				return err
			}
			b, err = s.readByte()
			if err != nil {
				return err
			}
			if b == '}' {
				return nil
			}
			if b != ',' {
				return fmt.Errorf("xapi: expected JSON object separator")
			}
		}
	case '[':
		if err = s.expect('['); err != nil {
			return err
		}
		if err = s.skipSpace(); err != nil {
			return err
		}
		if b, _ = s.peekByte(); b == ']' {
			_, err = s.readByte()
			return err
		}
		for {
			if err = s.skipValue(depth+1, maxDepth); err != nil {
				return err
			}
			if err = s.skipSpace(); err != nil {
				return err
			}
			b, err = s.readByte()
			if err != nil {
				return err
			}
			if b == ']' {
				return nil
			}
			if b != ',' {
				return fmt.Errorf("xapi: expected JSON array separator")
			}
		}
	default:
		_, err = s.scalar(0)
		return err
	}
}

func (s *jsonStream) readBlob(max int64, allowWhitespace bool) ([]byte, bool, error) {
	if err := s.skipSpace(); err != nil {
		return nil, false, err
	}
	if b, err := s.peekByte(); err != nil {
		return nil, false, err
	} else if b == 'n' {
		v, err := s.scalar(0)
		if err != nil {
			return nil, false, err
		}
		if !v.null {
			return nil, false, fmt.Errorf("xapi: invalid JSON null")
		}
		return nil, true, nil
	}
	acc := &blobAccumulator{max: max, allowWhitespace: allowWhitespace}
	if err := s.readStringBytesUnchecked(acc.Write); err != nil {
		return nil, false, err
	}
	b, err := acc.Close()
	return b, false, err
}

type streamValue struct {
	text   string
	blob   []byte
	isBlob bool
	null   bool
}

type streamGenericRow struct {
	status RowType
	values map[string]streamValue
}

func streamObjectKey(s *jsonStream, first *bool, max int64, names *dataset) (string, bool, error) {
	if err := s.skipSpace(); err != nil {
		return "", false, err
	}
	b, err := s.peekByte()
	if err != nil {
		return "", false, err
	}
	if !*first {
		if b == '}' {
			_, err = s.readByte()
			return "", true, err
		}
		if err := s.expect(','); err != nil {
			return "", false, err
		}
		if err := s.skipSpace(); err != nil {
			return "", false, err
		}
		if b, err = s.peekByte(); err != nil {
			return "", false, err
		} else if b == '}' {
			return "", false, fmt.Errorf("xapi: trailing JSON object comma")
		}
	} else if b == '}' {
		_, err = s.readByte()
		return "", true, err
	}
	*first = false
	key, err := s.readString(max, names)
	if err != nil {
		return "", false, err
	}
	if err := s.expect(':'); err != nil {
		return "", false, err
	}
	return key, false, nil
}

func streamArrayNext(s *jsonStream, first *bool) (bool, error) {
	if err := s.skipSpace(); err != nil {
		return false, err
	}
	b, err := s.peekByte()
	if err != nil {
		return false, err
	}
	if !*first {
		if b == ']' {
			_, err = s.readByte()
			return true, err
		}
		if err := s.expect(','); err != nil {
			return false, err
		}
		if err := s.skipSpace(); err != nil {
			return false, err
		}
		if b, err = s.peekByte(); err != nil {
			return false, err
		} else if b == ']' {
			return false, fmt.Errorf("xapi: trailing JSON array comma")
		}
	} else if b == ']' {
		_, err = s.readByte()
		return true, err
	}
	*first = false
	return false, nil
}

func (s *jsonStream) streamValue(f *field, o options) (streamValue, error) {
	if f != nil && f.typ == "BLOB" {
		b, null, err := s.readBlob(o.limits.MaxBlobBytes, o.base64WS)
		return streamValue{blob: b, isBlob: true, null: null}, err
	}
	v, err := s.scalar(o.limits.MaxScalarBytes)
	return streamValue{text: v.text, null: v.null}, err
}

func applyStreamValue(dst reflect.Value, f *field, v streamValue, o options) error {
	if v.null {
		return assignJSONNull(dst, o.jsonNull)
	}
	if f.typ == "BLOB" {
		if !v.isBlob {
			b, err := decodeBlobString(v.text, o.limits.MaxBlobBytes, o.base64WS)
			if err != nil {
				return err
			}
			v.blob = b
		}
		return assignBlobBytes(dst, v.blob)
	}
	return assignWithOptions(dst, v.text, f.typ, o.limits.MaxBlobBytes, o)
}

func decodeJSONStreaming(r io.Reader, data []byte, dst any, o options, s *schema) error {
	if o.exactLimits && o.limits.MaxDocumentBytes == 0 {
		return errDocumentLimit
	}
	if o.exactLimits && o.limits.MaxDepth == 0 {
		return fmt.Errorf("xapi: JSON depth limit exceeded")
	}
	js := &jsonStream{data: data, max: o.limits.MaxDocumentBytes}
	if r != nil {
		js.r = bufio.NewReader(r)
	}
	if err := js.expect('{'); err != nil {
		return err
	}
	root := reflect.ValueOf(dst).Elem()
	seenDatasets := map[string]bool{}
	rootKeys := map[string]bool{}
	versionSeen := false
	first := true
	for {
		key, done, err := streamObjectKey(js, &first, o.limits.MaxScalarBytes, nil)
		if err != nil {
			return err
		}
		if done {
			break
		}
		if rootKeys[key] && o.duplicates {
			return fmt.Errorf("xapi: duplicate JSON key %q", key)
		}
		rootKeys[key] = true
		switch key {
		case "version":
			v, err := js.scalar(o.limits.MaxScalarBytes)
			if err != nil || v.null || v.text != "1.0" {
				return fmt.Errorf("xapi: unsupported JSON version %q", v.text)
			}
			versionSeen = true
		case "Parameters":
			if err := decodeStreamParameters(js, root, s, o); err != nil {
				return err
			}
		case "Datasets":
			if err := decodeStreamDatasets(js, root, s, o, seenDatasets); err != nil {
				return err
			}
		default:
			if err := js.skipValue(1, o.limits.MaxDepth); err != nil {
				return err
			}
		}
	}
	if err := js.skipSpace(); err != nil && err != io.EOF {
		return err
	}
	if _, err := js.readByte(); err != io.EOF {
		if err == nil {
			return fmt.Errorf("xapi: trailing JSON data after root")
		}
		return err
	}
	if o.strict && !versionSeen && rootKeys["Parameters"] {
		return fmt.Errorf("xapi: JSON version is required")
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

func decodeStreamParameters(js *jsonStream, root reflect.Value, s *schema, o options) error {
	if err := js.expect('['); err != nil {
		return err
	}
	first := true
	for {
		done, err := streamArrayNext(js, &first)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if err := js.expect('{'); err != nil {
			return err
		}
		var id string
		var value streamValue
		valueSeen := false
		keys := map[string]bool{}
		objFirst := true
		for {
			key, done, err := streamObjectKey(js, &objFirst, o.limits.MaxScalarBytes, nil)
			if err != nil {
				return err
			}
			if done {
				break
			}
			if keys[key] && o.duplicates {
				return fmt.Errorf("xapi: duplicate parameter key %q", key)
			}
			keys[key] = true
			switch key {
			case "id":
				v, err := js.scalar(o.limits.MaxScalarBytes)
				if err != nil || v.null {
					return fmt.Errorf("xapi: parameter id must be a string")
				}
				id = v.text
			case "value":
				var f *field
				for i := range s.params {
					if s.params[i].name == id {
						f = &s.params[i]
					}
				}
				var err error
				value, err = js.streamValue(f, o)
				if err != nil {
					return err
				}
				valueSeen = true
			default:
				if err := js.skipValue(1, o.limits.MaxDepth); err != nil {
					return err
				}
			}
		}
		if valueSeen {
			for i := range s.params {
				f := &s.params[i]
				if f.name == id {
					if err := applyStreamValue(root.FieldByIndex(f.index), f, value, o); err != nil {
						return &PathError{Path: id, Err: err}
					}
				}
			}
		}
	}
}

func decodeStreamDatasets(js *jsonStream, root reflect.Value, s *schema, o options, seen map[string]bool) error {
	if err := js.expect('['); err != nil {
		return err
	}
	first := true
	count := 0
	for {
		done, err := streamArrayNext(js, &first)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		count++
		if limitCountExceeded(count, o.limits.MaxDatasets, o.exactLimits) {
			return fmt.Errorf("xapi: dataset limit exceeded")
		}
		if err := decodeStreamDataset(js, root, s, o, seen); err != nil {
			return err
		}
	}
}

func decodeStreamDataset(js *jsonStream, root reflect.Value, s *schema, o options, seen map[string]bool) error {
	if err := js.expect('{'); err != nil {
		return err
	}
	var id string
	var d *dataset
	consts := map[string]streamValue{}
	wireTypes := map[string]string{}
	var pending []streamGenericRow
	rowsBeforeID := false
	idSeen, columnInfoSeen, rowsSeen, columnListSeen := false, false, false, false
	keys := map[string]bool{}
	first := true
	for {
		key, done, err := streamObjectKey(js, &first, o.limits.MaxScalarBytes, nil)
		if err != nil {
			return err
		}
		if done {
			break
		}
		if keys[key] && o.duplicates {
			return fmt.Errorf("xapi: duplicate dataset key %q", key)
		}
		keys[key] = true
		switch key {
		case "id":
			v, err := js.scalar(o.limits.MaxScalarBytes)
			if err != nil || v.null {
				return fmt.Errorf("xapi: dataset id must be a string")
			}
			id = v.text
			if rowsBeforeID && len(s.datasets) == 1 && id != s.datasets[0].name {
				return fmt.Errorf("xapi: dataset id %q does not match rows received before id", id)
			}
			idSeen = true
			for i := range s.datasets {
				if s.datasets[i].name == id {
					if seen[id] && o.duplicates {
						return fmt.Errorf("xapi: duplicate dataset %q", id)
					}
					d = &s.datasets[i]
					seen[id] = true
				}
			}
		case "ColumnInfo":
			columnInfoSeen = true
			if err := decodeStreamColumnInfo(js, consts, wireTypes, o, &columnListSeen); err != nil {
				return err
			}
		case "Rows":
			rowsSeen = true
			if d != nil {
				if err := decodeStreamRows(js, root, d, o, consts, nil); err != nil {
					return err
				}
			} else if len(s.datasets) == 1 {
				d = &s.datasets[0]
				rowsBeforeID = true
				if err := decodeStreamRows(js, root, d, o, consts, nil); err != nil {
					return err
				}
			} else {
				if o.strict {
					return fmt.Errorf("xapi: Rows must follow dataset id when multiple datasets are defined")
				}
				var err error
				pending, err = readStreamGenericRows(js, o)
				if err != nil {
					return err
				}
			}
		default:
			if err := js.skipValue(1, o.limits.MaxDepth); err != nil {
				return err
			}
		}
	}
	if o.strict {
		if !idSeen || id == "" {
			return fmt.Errorf("xapi: dataset id is required")
		}
		if !columnInfoSeen || (!columnListSeen && len(consts) == 0) || !rowsSeen {
			return fmt.Errorf("xapi: dataset ColumnInfo/Column/Rows are required")
		}
		if d == nil {
			return fmt.Errorf("xapi: unknown dataset %q", id)
		}
	}
	if d != nil {
		if err := applyStreamConstants(root, d, o, consts); err != nil {
			return err
		}
		if err := validateWireColumns(d, wireTypes, o); err != nil {
			return err
		}
		if len(pending) > 0 {
			if err := decodeStreamRows(nil, root, d, o, consts, pending); err != nil {
				return err
			}
		}
	}
	return nil
}

func applyStreamConstants(root reflect.Value, d *dataset, o options, consts map[string]streamValue) error {
	if len(consts) == 0 {
		return nil
	}
	target := root.FieldByIndex(d.index)
	for i := 0; i < target.Len(); i++ {
		row := target.Index(i)
		if d.tracked {
			current := row.FieldByName("Current")
			if err := applyStreamConstantsToRow(current, d, o, consts); err != nil {
				return err
			}
			original := row.FieldByName("Original")
			if !original.IsNil() {
				if err := applyStreamConstantsToRow(original.Elem(), d, o, consts); err != nil {
					return err
				}
			}
			continue
		}
		if err := applyStreamConstantsToRow(row, d, o, consts); err != nil {
			return err
		}
		if d.orgRowIndex != nil {
			original := row.FieldByIndex(d.orgRowIndex)
			if !original.IsNil() {
				if err := applyStreamConstantsToRow(original.Elem(), d, o, consts); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func applyStreamConstantsToRow(row reflect.Value, d *dataset, o options, consts map[string]streamValue) error {
	for i := range d.constants {
		f := &d.constants[i]
		if value, ok := consts[f.name]; ok {
			if err := applyStreamValue(row.FieldByIndex(f.index), f, value, o); err != nil {
				return err
			}
		}

	}
	return nil
}
func decodeStreamColumnInfo(js *jsonStream, consts map[string]streamValue, wireTypes map[string]string, o options, columnListSeen *bool) error {
	if err := js.expect('{'); err != nil {
		return err
	}
	keys := map[string]bool{}
	columnCount := 0
	first := true
	for {
		key, done, err := streamObjectKey(js, &first, o.limits.MaxScalarBytes, nil)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if keys[key] && o.duplicates {
			return fmt.Errorf("xapi: duplicate ColumnInfo key %q", key)
		}
		keys[key] = true
		if key != "Column" && key != "ConstColumn" {
			if err := js.skipValue(1, o.limits.MaxDepth); err != nil {
				return err
			}
			continue
		}
		if key == "Column" {
			*columnListSeen = true
		}
		if err := js.expect('['); err != nil {
			return err
		}
		arrayFirst := true
		for {
			done, err := streamArrayNext(js, &arrayFirst)
			if err != nil {
				return err
			}
			if done {
				break
			}
			columnCount++
			if limitCountExceeded(columnCount, o.limits.MaxColumns, o.exactLimits) {
				return fmt.Errorf("xapi: column limit exceeded")
			}
			if err := js.expect('{'); err != nil {
				return err
			}
			id, typ, value := "", "", streamValue{}
			valueSeen := false
			entryKeys := map[string]bool{}
			entryFirst := true
			for {
				entryKey, entryDone, err := streamObjectKey(js, &entryFirst, o.limits.MaxScalarBytes, nil)
				if err != nil {
					return err
				}
				if entryDone {
					break
				}
				if entryKeys[entryKey] && o.duplicates {
					return fmt.Errorf("xapi: duplicate ColumnInfo entry key %q", entryKey)
				}
				entryKeys[entryKey] = true
				switch entryKey {
				case "id":
					v, err := js.scalar(o.limits.MaxScalarBytes)
					if err != nil || v.null {
						return fmt.Errorf("xapi: ColumnInfo id must be a string")
					}
					id = v.text
				case "type":
					v, err := js.scalar(o.limits.MaxScalarBytes)
					if err != nil || v.null {
						return fmt.Errorf("xapi: ColumnInfo type must be a string")
					}
					typ = strings.ToUpper(v.text)
				case "value":
					f := &field{name: id, typ: typ}
					value, err = js.streamValue(f, o)
					if err != nil {
						return err
					}
					valueSeen = true
				default:
					if err := js.skipValue(2, o.limits.MaxDepth); err != nil {
						return err
					}
				}
			}
			if id == "" {
				continue
			}
			if _, exists := wireTypes[id]; exists && o.duplicates {
				return fmt.Errorf("xapi: duplicate ColumnInfo column %q", id)
			}
			wireTypes[id] = typ
			if key == "ConstColumn" && valueSeen {
				consts[id] = value
			}
		}
	}
}

// Rows received before the dataset id are replayed through the same tracking logic.
func decodeStreamRows(js *jsonStream, root reflect.Value, d *dataset, o options, consts map[string]streamValue, buffered []streamGenericRow) error {
	if js != nil {
		if err := js.expect('['); err != nil {
			return err
		}
	}
	target := root.FieldByIndex(d.index)
	tracking := d.tracked || d.orgRowIndex != nil
	var seenFields []uint64
	if o.duplicates {
		seenFields = make([]uint64, (len(d.fields)+63)/64)
	}
	var pending reflect.Value
	rv := reflect.New(d.elem).Elem()
	var tracked reflect.Value
	if d.tracked {
		tracked = reflect.New(target.Type().Elem()).Elem()
	}
	emit := func(current reflect.Value, status RowType, original reflect.Value) {
		if d.tracked {
			tracked.SetZero()
			tracked.Field(0).SetUint(uint64(status))
			tracked.Field(1).Set(current)
			if original.IsValid() {
				tracked.FieldByName("Original").Set(original.Addr())
			}
			appendReflect(target, tracked)
		} else {
			if original.IsValid() {
				current.FieldByIndex(d.orgRowIndex).Set(original.Addr())
			}
			appendReflect(target, current)
		}
	}
	first := true
	for ri := 0; ; ri++ {
		if js != nil {
			done, err := streamArrayNext(js, &first)
			if err != nil {
				return err
			}
			if done {
				break
			}
		} else if ri == len(buffered) {
			break
		}
		if limitCountExceeded(ri+1, o.limits.MaxRows, o.exactLimits) {
			return fmt.Errorf("xapi: row limit exceeded for %s", d.name)
		}
		rv.SetZero()
		if err := applyStreamConstantsToRow(rv, d, o, consts); err != nil {
			return err
		}
		var status RowType
		if js != nil {
			var err error
			status, err = decodeStreamRow(js, d, o, rv, ri, seenFields)
			if err != nil {
				return err
			}
		} else {
			status = buffered[ri].status
			if err := applyBufferedRow(rv, d, o, buffered[ri], ri); err != nil {
				return err
			}
		}
		if d.rowTypeIndex != nil {
			rv.FieldByIndex(d.rowTypeIndex).SetUint(uint64(status))
		}
		if !tracking {
			if status == RowNormal || d.rowTypeIndex != nil {
				appendReflect(target, rv)
			} else if o.strict {
				return fmt.Errorf("xapi: row status %s requires Tracked dataset", d.name)
			}
			continue
		}
		if status == rowOriginal {
			if !pending.IsValid() {
				if o.strict {
					return fmt.Errorf("xapi: original row without update in %s[%d]", d.name, ri)
				}
				continue
			}
			emit(pending, RowUpdate, rv)
			// Only the original row escapes through a pointer.
			rv = pending
			pending = reflect.Value{}
			continue
		}
		if pending.IsValid() {
			if o.strict {
				return fmt.Errorf("xapi: update row missing original in %s[%d]", d.name, ri)
			}
			emit(pending, RowUpdate, reflect.Value{})
			pending = reflect.Value{}
		}
		if status == RowUpdate {
			pending = rv
			rv = reflect.New(d.elem).Elem()
		} else {
			emit(rv, status, reflect.Value{})
		}
	}
	if pending.IsValid() {
		if o.strict {
			return fmt.Errorf("xapi: update row missing original in %s", d.name)
		}
		emit(pending, RowUpdate, reflect.Value{})
	}
	return nil
}

func decodeStreamRow(js *jsonStream, d *dataset, o options, rv reflect.Value, ri int, seenFields []uint64) (RowType, error) {
	if err := js.expect('{'); err != nil {
		return 0, err
	}
	status := RowNormal
	clear(seenFields)
	var seenUnknown []string
	seenRowType := false
	first := true
	for {
		key, done, err := streamObjectKey(js, &first, o.limits.MaxScalarBytes, d)
		if err != nil {
			return 0, err
		}
		if done {
			break
		}
		if key == "_RowType_" {
			if seenRowType && o.duplicates {
				return 0, &PathError{Path: fmt.Sprintf("%s[%d].%s", d.name, ri, key), Err: fmt.Errorf("duplicate JSON key")}
			}
			seenRowType = true
			v, err := js.scalar(o.limits.MaxScalarBytes)
			if err != nil || v.null || (o.strict && !validRowTypeJSON(v.text)) {
				if err != nil {
					return 0, err
				}
				return 0, fmt.Errorf("xapi: invalid row type %q", v.text)
			}
			status = parseRowType(v.text)
			continue
		}
		fieldIndex, known := d.lookup[key]
		if known {
			if o.duplicates {
				word, bit := fieldIndex/64, uint(fieldIndex%64)
				if seenFields[word]&(uint64(1)<<bit) != 0 {
					return 0, &PathError{Path: fmt.Sprintf("%s[%d].%s", d.name, ri, key), Err: fmt.Errorf("duplicate JSON key")}
				}
				seenFields[word] |= uint64(1) << bit
			}
			f := &d.fields[fieldIndex]
			v, err := js.streamValue(f, o)
			if err != nil {
				return 0, err
			}
			if err := applyStreamValue(rv.FieldByIndex(f.index), f, v, o); err != nil {
				return 0, &PathError{Path: fmt.Sprintf("%s[%d].%s", d.name, ri, key), Err: err}
			}
			continue
		}
		if o.duplicates {
			for _, prior := range seenUnknown {
				if prior == key {
					return 0, &PathError{Path: fmt.Sprintf("%s[%d].%s", d.name, ri, key), Err: fmt.Errorf("duplicate JSON key")}
				}
			}
			seenUnknown = append(seenUnknown, key)
		}
		if o.unknown == ErrorUnknownColumns {
			return 0, &PathError{Path: fmt.Sprintf("%s[%d].%s", d.name, ri, key), Err: fmt.Errorf("unknown column")}
		}
		if err := js.skipValue(1, o.limits.MaxDepth); err != nil {
			return 0, err
		}
	}
	return status, nil
}

func readStreamGenericRows(js *jsonStream, o options) ([]streamGenericRow, error) {
	if err := js.expect('['); err != nil {
		return nil, err
	}
	var rows []streamGenericRow
	first := true
	for ri := 0; ; ri++ {
		done, err := streamArrayNext(js, &first)
		if err != nil {
			return nil, err
		}
		if done {
			return rows, nil
		}
		if limitCountExceeded(ri+1, o.limits.MaxRows, o.exactLimits) {
			return nil, fmt.Errorf("xapi: row limit exceeded")
		}
		if err := js.expect('{'); err != nil {
			return nil, err
		}
		row := streamGenericRow{values: map[string]streamValue{}}
		keys := map[string]bool{}
		objFirst := true
		for {
			key, done, err := streamObjectKey(js, &objFirst, o.limits.MaxScalarBytes, nil)
			if err != nil {
				return nil, err
			}
			if done {
				break
			}
			if keys[key] && o.duplicates {
				return nil, fmt.Errorf("xapi: duplicate JSON key %q", key)
			}
			keys[key] = true
			if key == "_RowType_" {
				v, err := js.scalar(o.limits.MaxScalarBytes)
				if err != nil {
					return nil, err
				}
				if v.null || (o.strict && !validRowTypeJSON(v.text)) {
					return nil, fmt.Errorf("xapi: invalid row type %q", v.text)
				}
				row.status = parseRowType(v.text)
				continue
			}
			v, err := js.streamValue(nil, o)
			if err != nil {
				return nil, err
			}
			row.values[key] = v
		}
		rows = append(rows, row)
	}
}

func applyBufferedRow(rv reflect.Value, d *dataset, o options, generic streamGenericRow, ri int) error {
	for key, v := range generic.values {
		fieldIndex, ok := d.lookup[key]
		if !ok {
			if o.unknown == ErrorUnknownColumns {
				return &PathError{Path: fmt.Sprintf("%s[%d].%s", d.name, ri, key), Err: fmt.Errorf("unknown column")}
			}
			continue
		}
		f := &d.fields[fieldIndex]
		if err := applyStreamValue(rv.FieldByIndex(f.index), f, v, o); err != nil {
			return &PathError{Path: fmt.Sprintf("%s[%d].%s", d.name, ri, key), Err: err}
		}
	}
	return nil
}
