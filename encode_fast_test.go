package xapi

import (
	"bufio"
	"bytes"
	"fmt"
	"reflect"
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
		[]byte("b"),
	}
	for _, v := range values {
		for _, typ := range scalarTypes {
			checkScalarValue(t, v, typ)
		}
	}
}

func FuzzEncodeScalarValueMatchesEncodeScalar(f *testing.F) {
	f.Add("x", int64(1), uint64(2), true)
	f.Fuzz(func(t *testing.T, s string, i int64, u uint64, b bool) {
		for _, typ := range scalarTypes {
			for _, v := range []any{s, namedString(s), i, int32(i), u, uint8(u), b} {
				checkScalarValue(t, v, typ)
			}
		}
	})
}
