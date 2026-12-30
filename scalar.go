package xapi

import (
	"encoding"
	"encoding/base64"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
)

type Decimal string

// LexicalValue is an explicitly wire-preserving scalar for applications that
// need the original text without selecting a narrower Go primitive.
type LexicalValue string

func (v LexicalValue) String() string               { return string(v) }
func (v LexicalValue) MarshalText() ([]byte, error) { return []byte(v), nil }
func (v *LexicalValue) UnmarshalText(b []byte) error {
	*v = LexicalValue(string(b))
	return nil
}

func (d Decimal) String() string                { return string(d) }
func (d Decimal) MarshalText() ([]byte, error)  { return []byte(d), nil }
func (d *Decimal) UnmarshalText(b []byte) error { *d = Decimal(string(b)); return nil }

type Date string
type Time string
type DateTime string

var _ encoding.TextMarshaler = Decimal("")

func encodeScalar(v any, typ string) (string, error) {
	if v == nil {
		return "", nil
	}
	switch typ {
	case "BLOB":
		b, ok := v.([]byte)
		if !ok {
			return "", &TypeError{Want: "[]byte", Got: typeName(v)}
		}
		return base64.StdEncoding.EncodeToString(b), nil
	case "STRING", "DATE", "TIME", "DATETIME", "DECIMAL", "BIGDECIMAL":
		if t, ok := v.(encoding.TextMarshaler); ok {
			b, e := t.MarshalText()
			s := string(b)
			if strings.ContainsRune(s, 0) {
				return "", fmt.Errorf("xapi: NUL is not allowed")
			}
			return s, e
		}
		s := stringValue(v)
		if strings.ContainsRune(s, 0) {
			return "", fmt.Errorf("xapi: NUL is not allowed")
		}
		return s, nil
	default:
		s := stringValue(v)
		if strings.ContainsRune(s, 0) {
			return "", fmt.Errorf("xapi: NUL is not allowed")
		}
		return s, nil
	}
}

var (
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
	stringerType      = reflect.TypeFor[fmt.Stringer]()
	errorType         = reflect.TypeFor[error]()
	formatterType     = reflect.TypeFor[fmt.Formatter]()
	plainScalarTypes  sync.Map // reflect.Type -> bool
	decimalType       = reflect.TypeFor[Decimal]()
	lexicalValueType  = reflect.TypeFor[LexicalValue]()
)

// plainScalarType reports whether encodeScalar formats values of t by kind
// alone: a string, bool, float or integer type whose values have no MarshalText,
// String, Error or Format method for encodeScalar or fmt to call.
func plainScalarType(t reflect.Type) bool {
	if plain, ok := plainScalarTypes.Load(t); ok {
		return plain.(bool)
	}
	plain := false
	switch t.Kind() {
	case reflect.String, reflect.Bool, reflect.Float32, reflect.Float64,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		plain = !t.Implements(textMarshalerType) && !t.Implements(stringerType) &&
			!t.Implements(errorType) && !t.Implements(formatterType)
	}
	plainScalarTypes.Store(t, plain)
	return plain
}

// encodeScalarValue is encodeScalar(v.Interface(), typ) without boxing v or
// going through fmt when its type is plain; the result is the same.
func encodeScalarValue(v reflect.Value, typ string) (string, error) {
	if typ == "BLOB" {
		return encodeScalar(v.Interface(), typ)
	}
	if t := v.Type(); t == decimalType || t == lexicalValueType {
		// MarshalText and String both give the text itself.
		if s := v.String(); strings.IndexByte(s, 0) < 0 {
			return s, nil
		}
		return encodeScalar(v.Interface(), typ)
	}
	if plainScalarType(v.Type()) {
		switch v.Kind() {
		case reflect.String:
			if s := v.String(); strings.IndexByte(s, 0) < 0 {
				return s, nil
			}
		case reflect.Bool:
			return strconv.FormatBool(v.Bool()), nil
		case reflect.Float32:
			return strconv.FormatFloat(v.Float(), 'g', -1, 32), nil // fmt's %v
		case reflect.Float64:
			return strconv.FormatFloat(v.Float(), 'g', -1, 64), nil
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return strconv.FormatInt(v.Int(), 10), nil
		default:
			return strconv.FormatUint(v.Uint(), 10), nil
		}
	}
	return encodeScalar(v.Interface(), typ)
}

// scalarLenAtMost reports whether the lexical of v, a plain bool, integer or
// float, is at most n bytes without formatting it.
func scalarLenAtMost(v reflect.Value, n int64) bool {
	if !plainScalarType(v.Type()) {
		return false
	}
	switch v.Kind() {
	case reflect.String:
		return false
	case reflect.Float32, reflect.Float64:
		return n >= maxFloatLexical
	default:
		return n >= maxIntegerLexical
	}
}

const (
	maxIntegerLexical = 20 // "false", or a sign and at most 19 digits, or 20 digits
	maxFloatLexical   = 24 // shortest %g: sign, 17 digits, point, e-308
)

// Pack short values into shared immutable string storage. Builder only appends,
// so previously assigned strings stay valid across rows and buffer growth.
type scalarBuffer struct {
	strings.Builder
	start int
}

func (s *scalarBuffer) Reset() {
	const block = 4096
	// Leave room for a short scalar without growing and copying a full block.
	if s.Builder.Len() >= block-64 {
		s.Builder.Reset()
		s.Builder.Grow(block)
	}
	s.start = s.Builder.Len()
}

func (s *scalarBuffer) String() string { return s.Builder.String()[s.start:] }
func (s *scalarBuffer) Len() int       { return s.Builder.Len() - s.start }
