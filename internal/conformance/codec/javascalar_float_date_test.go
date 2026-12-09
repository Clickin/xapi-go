package codec

import (
	"math"
	"strconv"
	"strings"
	"testing"
)

// javaFloatStringReference is the string-building javaFloatString that the
// buffer version replaced; both must agree.
func javaFloatStringReference(x float64, bits int) string {
	switch {
	case math.IsNaN(x):
		return "NaN"
	case math.IsInf(x, 1):
		return "Infinity"
	case math.IsInf(x, -1):
		return "-Infinity"
	case x == 0:
		if math.Signbit(x) {
			return "-0.0"
		}
		return "0.0"
	}
	sign := ""
	if x < 0 {
		sign, x = "-", -x
	}
	// Shortest digits and decimal exponent: d.ddd x 10^exp.
	sci := strconv.FormatFloat(x, 'e', -1, bits)
	mantissa, expText, _ := strings.Cut(sci, "e")
	exp, _ := strconv.Atoi(expText)
	digits := strings.Replace(mantissa, ".", "", 1)
	if x >= 1e-3 && x < 1e7 {
		if exp >= 0 {
			if len(digits) <= exp+1 {
				return sign + digits + strings.Repeat("0", exp+1-len(digits)) + ".0"
			}
			return sign + digits[:exp+1] + "." + digits[exp+1:]
		}
		return sign + "0." + strings.Repeat("0", -exp-1) + digits
	}
	out := sign + digits[:1] + "."
	if len(digits) > 1 {
		out += digits[1:]
	} else {
		out += "0"
	}
	return out + "E" + strconv.Itoa(exp)
}

func checkJavaFloatString(t *testing.T, x float64) {
	t.Helper()
	for _, bits := range []int{32, 64} {
		v := x
		if bits == 32 {
			v = float64(float32(x))
		}
		if got, want := javaFloatString(v, bits), javaFloatStringReference(v, bits); got != want {
			t.Fatalf("%v (%d bits): got %q, want %q", v, bits, got, want)
		}
	}
}

var floatSeeds = []float64{
	0, math.Copysign(0, -1), 1, -1, 0.125, 0.001, 0.000999, 9999999, 1e7, 1e-7, 123.456, 1e21, 1e-300,
	math.MaxFloat64, math.SmallestNonzeroFloat64, math.MaxFloat32, math.Inf(1), math.Inf(-1), math.NaN(), 100, 1234567.5,
}

func TestJavaFloatStringMatchesReference(t *testing.T) {
	for _, x := range floatSeeds {
		checkJavaFloatString(t, x)
	}
}

func FuzzJavaFloatStringMatchesReference(f *testing.F) {
	for _, x := range floatSeeds {
		f.Add(math.Float64bits(x))
	}
	f.Fuzz(func(t *testing.T, bits uint64) { checkJavaFloatString(t, math.Float64frombits(bits)) })
}

// canonicalDate must only keep lexicals the full conversion keeps.
func checkCanonicalDate(t *testing.T, value string) {
	t.Helper()
	for _, typ := range []string{"DATE", "TIME", "DATETIME"} {
		if !canonicalDate(value, typ) {
			continue
		}
		dt, ok := javaDate(value, typ)
		if !ok {
			t.Fatalf("%q %s: canonical but not a date", value, typ)
		}
		if got := formatJavaDate(dt, typ); got != value {
			t.Fatalf("%q %s: canonical, conversion gives %q", value, typ, got)
		}
	}
}

var dateSeeds = []string{
	"20261209", "20260230", "20261301", "00000101", "99991231", "235959999", "240000000", "123060000",
	"20261209112233000", "20261209240000000", "20240229000000000", "20230229000000000", "2026120911223",
	"2026-12-09", "２０２６１２０９",
}

func TestCanonicalDate(t *testing.T) {
	for _, v := range dateSeeds {
		checkCanonicalDate(t, v)
	}
	if !canonicalDate("20261209112233000", "DATETIME") || canonicalDate("20260230", "DATE") {
		t.Fatal("canonicalDate misjudges a plain case")
	}
}

func FuzzCanonicalDate(f *testing.F) {
	for _, v := range dateSeeds {
		f.Add(v)
	}
	f.Fuzz(checkCanonicalDate)
}
