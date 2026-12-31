package xapi

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"

	driver "github.com/Clickin/xapi-go/internal/conformance/codec"
)

// valuePlan is what a field's static Go type decides once, at schema
// compilation, instead of for every value encoded: how to reach the scalar
// through pointers and Optionals, how to format it, and the forms of the
// field's type and name the writers need. Its methods give exactly what the
// type-inspecting helpers (optionalValueState, missingValue, optionalField,
// encodeScalarValue) give for values of that type.
type valuePlan struct {
	compiled     bool
	steps        []unwrapStep
	optionalType bool // optionalField: an Optional, perhaps behind pointers
	nilable      bool // a slice, map or interface, nil when missing
	enc          scalarEncoding
	normType     string // the type as the conformance codec normalizes it
	xmlName      [2]string
	xmlNameOK    [2]bool // xmlName[0] for XPLATFORM, [1] for Nexacro
	xmlDecodeInt bool    // no pointer, custom unmarshaller or date validation
	xmlInt       bool    // a signed integer that Java writes as-is
	jsonKey      string  // the id quoted as json.Marshal quotes it, and a colon
}

// unwrapStep is one level between a field and its scalar: a pointer to
// follow, or an Optional's Present, Null and Value fields.
type unwrapStep struct {
	pointer              bool
	present, null, value []int
}

type scalarEncoding uint8

const (
	encGeneric scalarEncoding = iota // encodeScalarValue decides per value
	encText                          // Decimal, LexicalValue: the text itself
	encString
	encBool
	encInt
	encUint
	encFloat32
	encFloat64
)

// maxUnwrapSteps bounds pointer chains such as type P *P.
const maxUnwrapSteps = 16

func compileValuePlan(t reflect.Type, typ, name string) valuePlan {
	p := valuePlan{compiled: true, normType: strings.ToUpper(defaultWireType(typ))}
	switch t.Kind() {
	case reflect.Slice, reflect.Map, reflect.Interface:
		p.nilable = true
	}
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	p.optionalType = isOptionalType(base)
	cur := t
	for {
		if len(p.steps) == maxUnwrapSteps {
			return valuePlan{}
		}
		if cur.Kind() == reflect.Pointer {
			p.steps = append(p.steps, unwrapStep{pointer: true})
			cur = cur.Elem()
			continue
		}
		if l := optionalLayoutOf(cur); l.ok {
			p.steps = append(p.steps, unwrapStep{present: l.present, null: l.null, value: l.value})
			cur = cur.FieldByIndex(l.value).Type
			continue
		}
		break
	}
	p.enc = scalarEncodingOf(cur, typ)
	if p.enc == encInt && len(p.steps) == 0 {
		p.xmlDecodeInt = typ != "DATE" && typ != "TIME" && typ != "DATETIME" && !reflect.PointerTo(t).Implements(textUnmarshalerType)
		switch typ {
		case "LONG", "ULONG", "DECIMAL", "BIGDECIMAL", "STRING":
			p.xmlInt = true
		case "SHORT", "INT", "UINT":
			p.xmlInt = cur.Bits() <= 32
		}
	}
	key, _ := json.Marshal(name)
	p.jsonKey = string(key) + ":"
	for i, xp := range []bool{true, false} {
		if escaped, err := driver.EscapeXML(name, xp); err == nil {
			p.xmlName[i], p.xmlNameOK[i] = escaped, true
		}
	}
	return p
}

func defaultWireType(typ string) string {
	if typ == "" {
		return "STRING"
	}
	return typ
}

func scalarEncodingOf(t reflect.Type, typ string) scalarEncoding {
	switch {
	case typ == "BLOB":
		return encGeneric
	case t == decimalType || t == lexicalValueType:
		return encText
	case !plainScalarType(t):
		return encGeneric
	}
	switch t.Kind() {
	case reflect.String:
		return encString
	case reflect.Bool:
		return encBool
	case reflect.Float32:
		return encFloat32
	case reflect.Float64:
		return encFloat64
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return encInt
	default:
		return encUint
	}
}

// state is optionalValueState for a value of the field's type.
func (p *valuePlan) state(v reflect.Value) (value reflect.Value, missing, null bool) {
	if !p.compiled {
		return optionalValueState(v)
	}
	for _, s := range p.steps {
		if s.pointer {
			if v.IsNil() {
				return reflect.Value{}, true, false
			}
			v = v.Elem()
			continue
		}
		if !v.FieldByIndex(s.present).Bool() {
			return reflect.Value{}, true, false
		}
		null = v.FieldByIndex(s.null).Bool()
		v = v.FieldByIndex(s.value)
	}
	return v, false, null
}

// absent is (optional || optionalField(v)) && missingValue(v).
func (p *valuePlan) absent(v reflect.Value, optional bool) bool {
	if !p.compiled {
		return (optional || optionalField(v)) && missingValue(v)
	}
	if !optional && !p.optionalType {
		return false
	}
	if _, missing, _ := p.state(v); missing {
		return true
	}
	return p.nilable && v.IsNil()
}

// encode is encodeScalarValue for the scalar state reached.
func (p *valuePlan) encode(v reflect.Value, typ string) (string, error) {
	switch p.enc {
	case encText, encString:
		if s := v.String(); strings.IndexByte(s, 0) < 0 {
			return s, nil
		}
	case encBool:
		return strconv.FormatBool(v.Bool()), nil
	case encInt:
		return strconv.FormatInt(v.Int(), 10), nil
	case encUint:
		return strconv.FormatUint(v.Uint(), 10), nil
	case encFloat32:
		return strconv.FormatFloat(v.Float(), 'g', -1, 32), nil
	case encFloat64:
		return strconv.FormatFloat(v.Float(), 'g', -1, 64), nil
	}
	return encodeScalarValue(v, typ)
}

// lenAtMost is scalarLenAtMost for the scalar state reached.
func (p *valuePlan) lenAtMost(v reflect.Value, n int64) bool {
	switch p.enc {
	case encBool, encInt, encUint:
		return n >= maxIntegerLexical
	case encFloat32, encFloat64:
		return n >= maxFloatLexical
	case encGeneric:
		return scalarLenAtMost(v, n)
	}
	return false
}
