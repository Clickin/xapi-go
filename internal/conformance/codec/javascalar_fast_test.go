package codec

import "testing"

// The canonical fast paths must give what the full conversions give.

func checkCanonicalFastPaths(t *testing.T, value string) {
	t.Helper()
	if plainDecimal(value) && !javaDoublePattern.MatchString(value) {
		t.Fatalf("plainDecimal accepted %q outside javaDoublePattern", value)
	}
	if canonicalPlainDecimal(value) {
		if got, ok := convertJavaBigDecimal(value); !ok || got != value {
			t.Fatalf("BigDecimal %q: fast path keeps it, conversion gives %q %v", value, got, ok)
		}
	}
	if value == "" {
		return
	}
	for _, bits := range []int{32, 64} {
		if got, want := javaInteger(value, bits), convertJavaInteger(value, bits); got != want {
			t.Fatalf("integer %q (%d bits): fast path gives %q, conversion %q", value, bits, got, want)
		}
	}
	if got, ok := javaBigDecimal(value); true {
		want, wantOK := convertJavaBigDecimal(value)
		if got != want || ok != wantOK {
			t.Fatalf("BigDecimal %q: got %q %v, conversion %q %v", value, got, ok, want, wantOK)
		}
	}
}

func TestPlainDecimal(t *testing.T) {
	for _, value := range []string{"0.", "-0.0", "001.20", "-123.456"} {
		if !plainDecimal(value) || !javaDoublePattern.MatchString(value) {
			t.Errorf("missed decimal %q", value)
		}
	}
	for _, value := range []string{"", "-", ".", "-.5", "+1.0", "1", "1.2.3", "1.e2", "1.f", "１.0", "0.\xff"} {
		if plainDecimal(value) {
			t.Errorf("unexpected plain decimal %q", value)
		}
	}
}

var canonicalSeeds = []string{
	"0", "-0", "+0", "00", "7", "-7", "007", "+5", "1000", "-1000", "2147483647", "2147483648",
	"-2147483648", "-2147483649", "9223372036854775807", "9223372036854775808", "1,000",
	"0.0", "-0.0", "0.00", "-0.00", "0.5", "-0.5", "65.7700", "100.00", "12.", ".5", "-.5",
	"0.000001", "0.0000001", "0.0000000", "1e3", "1E-7", "1.5e2", "0x1F", " 12", "12 ", "1.2.3", "-", ".",
}

func TestCanonicalFastPaths(t *testing.T) {
	for _, v := range canonicalSeeds {
		checkCanonicalFastPaths(t, v)
	}
}

func FuzzCanonicalFastPaths(f *testing.F) {
	for _, v := range canonicalSeeds {
		f.Add(v)
	}
	f.Fuzz(checkCanonicalFastPaths)
}
