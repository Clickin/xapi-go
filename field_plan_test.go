package xapi

import (
	"fmt"
	"reflect"
	"testing"

	driver "github.com/Clickin/xapi-go/internal/conformance/codec"
)

func escapeForTest(s string, xp bool) (string, error) { return driver.EscapeXML(s, xp) }

type planNamedInt int64
type planStringer string

func (s planStringer) String() string { return "S:" + string(s) }

// planValues builds values of t: zero, and for pointers and Optionals each
// nil, absent, null and set layer, with scalars from seed.
func planValues(t reflect.Type, seed int) []reflect.Value {
	switch {
	case t.Kind() == reflect.Pointer:
		out := []reflect.Value{reflect.Zero(t)}
		for _, e := range planValues(t.Elem(), seed) {
			p := reflect.New(t.Elem())
			p.Elem().Set(e)
			out = append(out, p)
		}
		return out
	case isOptionalType(t):
		l := optionalLayoutOf(t)
		out := []reflect.Value{reflect.Zero(t)}
		for _, e := range planValues(t.FieldByIndex(l.value).Type, seed) {
			for _, null := range []bool{false, true} {
				o := reflect.New(t).Elem()
				o.FieldByIndex(l.present).SetBool(true)
				o.FieldByIndex(l.null).SetBool(null)
				o.FieldByIndex(l.value).Set(e)
				out = append(out, o)
			}
		}
		return out
	}
	v := reflect.New(t).Elem()
	zero := reflect.New(t).Elem()
	switch t.Kind() {
	case reflect.String:
		v.SetString([]string{"x", "", "a\x00b", "검사 결과"}[seed%4])
	case reflect.Bool:
		v.SetBool(seed%2 == 0)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(seed*37 - 50))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(seed * 41))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(seed) * 0.37)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(t, 1, 1))
	case reflect.Interface:
		v.Set(reflect.ValueOf(seed))
	}
	return []reflect.Value{zero, v}
}

var planTypes = []reflect.Type{
	reflect.TypeFor[string](), reflect.TypeFor[int32](), reflect.TypeFor[int64](), reflect.TypeFor[uint8](),
	reflect.TypeFor[bool](), reflect.TypeFor[float64](), reflect.TypeFor[float32](), reflect.TypeFor[planNamedInt](),
	reflect.TypeFor[planStringer](), reflect.TypeFor[Decimal](), reflect.TypeFor[LexicalValue](), reflect.TypeFor[DateTime](),
	reflect.TypeFor[*string](), reflect.TypeFor[**int64](), reflect.TypeFor[*Decimal](),
	reflect.TypeFor[Optional[string]](), reflect.TypeFor[Optional[int64]](), reflect.TypeFor[*Optional[string]](),
	reflect.TypeFor[Optional[*int64]](), reflect.TypeFor[Optional[Decimal]](), reflect.TypeFor[*Optional[*Decimal]](),
	reflect.TypeFor[Optional[Optional[string]]](), reflect.TypeFor[[]byte](), reflect.TypeFor[any](),
}

func sameValue(a, b reflect.Value) bool {
	if a.IsValid() != b.IsValid() {
		return false
	}
	return !a.IsValid() || a.Type() == b.Type() && fmt.Sprintf("%#v", a.Interface()) == fmt.Sprintf("%#v", b.Interface())
}

// Every plan method must answer what the helper it replaces answers.
func TestValuePlanMatchesHelpers(t *testing.T) {
	for _, typ := range planTypes {
		for _, wire := range []string{"STRING", "INT", "BIGDECIMAL", "BLOB", "", "DATETIME", "DOUBLE"} {
			p := compileValuePlan(typ, wire, "id")
			if !p.compiled {
				t.Fatalf("%v: not compiled", typ)
			}
			for seed := range 4 {
				for _, v := range planValues(typ, seed) {
					for _, optional := range []bool{false, true} {
						if got, want := p.absent(v, optional), (optional || optionalField(v)) && missingValue(v); got != want {
							t.Fatalf("%v %#v optional=%v: absent %v, want %v", typ, v, optional, got, want)
						}
					}
					gv, gm, gn := p.state(v)
					wv, wm, wn := optionalValueState(v)
					if gm != wm || gn != wn || !sameValue(gv, wv) {
						t.Fatalf("%v %#v: state %v %v %v, want %v %v %v", typ, v, gv, gm, gn, wv, wm, wn)
					}
					if gm || gn || !gv.IsValid() {
						continue
					}
					got, gotErr := p.encode(gv, wire)
					want, wantErr := encodeScalarValue(gv, wire)
					if got != want || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
						t.Fatalf("%v %#v as %q: encode %q %v, want %q %v", typ, gv, wire, got, gotErr, want, wantErr)
					}
					if wire == "BLOB" {
						continue // enforceScalarLimit checks BLOB by byte length before this
					}
					for _, n := range []int64{0, 5, 20, 24, 100} {
						if p.lenAtMost(gv, n) && (gotErr != nil || int64(len(got)) > n) {
							t.Fatalf("%v %#v: lenAtMost(%d) but lexical is %q", typ, gv, n, got)
						}
					}
				}
			}
		}
	}
}

func TestValuePlanNames(t *testing.T) {
	for _, name := range []string{"FILE_NAME", "a b", "<x>", "bad\x01", "\xff"} {
		p := compileValuePlan(reflect.TypeFor[string](), "STRING", name)
		for i, xp := range []bool{true, false} {
			want, err := escapeForTest(name, xp)
			if p.xmlNameOK[i] != (err == nil) || err == nil && p.xmlName[i] != want {
				t.Fatalf("%q xp=%v: %q %v, want %q %v", name, xp, p.xmlName[i], p.xmlNameOK[i], want, err)
			}
		}
	}
}
