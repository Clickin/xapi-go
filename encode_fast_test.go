package xapi

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"testing"

	driver "github.com/Clickin/xapi-go/internal/conformance/codec"
)

// The writer's escaping must give what driver.EscapeXML gives, errors included.
func checkXMLText(t *testing.T, s string, xp bool) {
	t.Helper()
	var buf bytes.Buffer
	x := &driverXMLWriter{w: bufio.NewWriter(&buf), xp: xp}
	x.text(s)
	_ = x.w.Flush()
	want, wantErr := driver.EscapeXML(s, xp)
	if fmt.Sprint(x.err) != fmt.Sprint(wantErr) {
		t.Fatalf("%q xp=%v: error %v, want %v", s, xp, x.err, wantErr)
	}
	if wantErr == nil && buf.String() != want {
		t.Fatalf("%q xp=%v: wrote %q, want %q", s, xp, buf.String(), want)
	}
}

var xmlTextSeeds = []string{
	"", "plain", "a b", "<&>\"'", "검사결과 2026년 & 첨부.pdf", "tab\there", "lf\ncr\r", "\x00", "\x01x",
	"\x1f", "\x7f", "\xff", "a\xc3", " ", "�", "😀 x",
}

func TestXMLTextMatchesEscapeXML(t *testing.T) {
	for _, s := range xmlTextSeeds {
		checkXMLText(t, s, true)
		checkXMLText(t, s, false)
	}
}

func FuzzXMLTextMatchesEscapeXML(f *testing.F) {
	for _, s := range xmlTextSeeds {
		f.Add(s, true)
		f.Add(s, false)
	}
	f.Fuzz(checkXMLText)
}

type stringerInt int

func (s stringerInt) String() string { return "S" }

type namedString string

// encodeScalarValue must give what encodeScalar gives on the boxed value.
func checkScalarValue(t *testing.T, v any, typ string) {
	t.Helper()
	got, gotErr := encodeScalarValue(reflect.ValueOf(v), typ)
	want, wantErr := encodeScalar(v, typ)
	if got != want || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
		t.Fatalf("%T %#v as %s: got %q %v, want %q %v", v, v, typ, got, gotErr, want, wantErr)
	}
}

var scalarTypes = []string{"STRING", "INT", "LONG", "BIGDECIMAL", "DECIMAL", "BOOLEAN", "DATETIME", "DOUBLE"}

func TestEncodeScalarValueMatchesEncodeScalar(t *testing.T) {
	values := []any{
		"", "x", "a\x00b", namedString("n"), Decimal("1.50"), LexicalValue("lex"), stringerInt(3),
		true, false, int(-1), int8(-128), int16(7), int32(1 << 30), int64(-1 << 63),
		uint(1), uint8(255), uint16(9), uint32(1 << 31), uint64(1<<64 - 1), 1.5, float32(0.1),
		math.Inf(1), math.Inf(-1), math.NaN(), math.Copysign(0, -1), 1e21, 1e20, 1e-5, -math.MaxFloat64,
		math.SmallestNonzeroFloat64, float32(math.MaxFloat32), Decimal("a\x00"),
		[]byte("b"),
	}
	for _, v := range values {
		for _, typ := range scalarTypes {
			checkScalarValue(t, v, typ)
		}
	}
}

func FuzzEncodeScalarValueMatchesEncodeScalar(f *testing.F) {
	f.Add("x", int64(1), uint64(2), true, math.Float64bits(0.125))
	f.Fuzz(func(t *testing.T, s string, i int64, u uint64, b bool, fbits uint64) {
		x := math.Float64frombits(fbits)
		for _, typ := range scalarTypes {
			for _, v := range []any{s, namedString(s), Decimal(s), LexicalValue(s), i, int32(i), u, uint8(u), b, x, float32(x)} {
				checkScalarValue(t, v, typ)
			}
		}
		// The limit pass skips formatting floats on this bound.
		if n := len(strconv.FormatFloat(x, 'g', -1, 64)); n > maxFloatLexical {
			t.Fatalf("%v formats to %d bytes, over maxFloatLexical", x, n)
		}
	})
}

// writeJSONString must write what json.Marshal writes.
func checkJSONString(t *testing.T, s string) {
	t.Helper()
	var buf bytes.Buffer
	bw := bufio.NewWriter(&buf)
	_ = writeJSONString(&trackedWriter{w: bw}, s)
	_ = bw.Flush()
	want, _ := json.Marshal(s)
	if buf.String() != string(want) {
		t.Fatalf("%q: wrote %s, want %s", s, buf.String(), want)
	}
	if got, want := jsonValidScalar(s), json.Valid([]byte(s)); got != want {
		t.Fatalf("%q: jsonValidScalar %v, json.Valid %v", s, got, want)
	}
}

var jsonStringSeeds = []string{
	"", "plain", "검사 결과", `q"uote`, `back\slash`, "<tag>&amp;", "\b\f\n\r\t", "\x00\x1f", "\x7f", "\xff",
	"a\xe2\x80", "  ", "‧", "😀", "0", "-0", "01", "1.", "1.5e+10", "-1E-3", " 1", "1 ",
	"true", "null", "NaN", "+1", ".5", "1e", "9223372036854775808",
}

func TestJSONStringMatchesMarshal(t *testing.T) {
	for _, s := range jsonStringSeeds {
		checkJSONString(t, s)
	}
}

func FuzzJSONStringMatchesMarshal(f *testing.F) {
	for _, s := range jsonStringSeeds {
		f.Add(s)
	}
	f.Fuzz(checkJSONString)
}

func TestXMLIntegerCellMatchesNormalizedText(t *testing.T) {
	row := reflect.ValueOf(struct {
		Small    int32
		Large    int64
		Custom   stringerInt
		Unsigned uint64
	}{math.MinInt32, math.MinInt64, 17, math.MaxUint64})
	for _, typ := range []string{"SHORT", "INT", "UINT", "LONG", "ULONG", "DECIMAL", "BIGDECIMAL", "STRING", "BOOLEAN"} {
		for i := range row.NumField() {
			v := row.Field(i)
			f := field{index: []int{i}, name: "id", typ: typ, plan: compileValuePlan(v.Type(), typ, "id")}
			want, err := xmlFieldCell(v, &f)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			x := &driverXMLWriter{w: bufio.NewWriterSize(&buf, 16), xp: true}
			if err := x.cell(&f, row, reflect.Value{}, "", false); err != nil {
				t.Fatal(err)
			}
			if err := x.w.Flush(); err != nil {
				t.Fatal(err)
			}
			expected := "<Col id=\"id\">" + want.lexical + "</Col>\n"
			if want.absent() {
				expected = ""
			}
			if got := buf.String(); got != expected {
				t.Fatalf("%v as %s: wrote %q, want %q", v.Type(), typ, got, expected)
			}
		}
	}
}

func TestJSONNumberMatchesLexical(t *testing.T) {
	for _, x := range []any{int64(math.MinInt64), uint64(math.MaxUint64), float32(1.25), math.MaxFloat64, math.Inf(1), math.Inf(-1), math.NaN(), math.Copysign(0, -1), stringerInt(3)} {
		v := reflect.ValueOf(x)
		for _, typ := range []string{"INT", "ULONG", "DOUBLE", "BIGDECIMAL", "STRING"} {
			p := compileValuePlan(v.Type(), typ, "id")
			s, err := encodeScalarValue(v, typ)
			if err != nil {
				t.Fatal(err)
			}
			want := []byte(s)
			if typ == "BIGDECIMAL" || typ == "STRING" || !json.Valid(want) {
				want, _ = json.Marshal(s)
			}
			var buf bytes.Buffer
			w := &trackedWriter{w: bufio.NewWriterSize(&buf, 16)}
			if err := writeJSONScalar(w, v, typ, &p); err != nil {
				t.Fatal(err)
			}
			if err := w.w.Flush(); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(buf.Bytes(), want) {
				t.Fatalf("%T as %s: got %s, want %s", x, typ, buf.Bytes(), want)
			}
		}
	}
}
