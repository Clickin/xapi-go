package codec

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// The drivers convert every scalar lexical through StringTypeConverter, in
// both directions. These functions reproduce it and the Java toString forms
// of the results.

var (
	javaIntegerPattern    = regexp.MustCompile(`^[+-]?\d+$`)
	javaHexIntPattern     = regexp.MustCompile(`^[+-]?[0-9a-fA-F]+$`)
	javaBigDecimalPattern = regexp.MustCompile(`^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$`)
	javaDoublePattern     = regexp.MustCompile(`^[+-]?(?:NaN|Infinity|(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?[fFdD]?)$`)
	javaHexDoublePattern  = regexp.MustCompile(`^[+-]?0[xX](?:[0-9a-fA-F]+\.?[0-9a-fA-F]*|\.[0-9a-fA-F]+)[pP][+-]?\d+[fFdD]?$`)
)

func removeGroupingSeparator(value string) string {
	return strings.ReplaceAll(value, ",", "")
}

// javaTrimIfSpace trims like StringTypeConverter.needTrim: only when the value
// starts or ends with a space, and then with String.trim.
func javaTrimIfSpace(value string) string {
	if value == "" || value[0] != ' ' && (len(value) == 1 || value[len(value)-1] != ' ') {
		return value
	}
	return strings.TrimFunc(value, func(r rune) bool { return r <= ' ' })
}

// javaInteger is StringTypeConverter.toInt (bits 32) and toLong (bits 64).
func javaInteger(value string, bits int) string {
	if value == "" {
		return "0"
	}
	if canonicalInteger(value) {
		// Already the toString form of its value: no sign, separator or
		// leading zero to drop. It stays as it is when it fits.
		if _, err := strconv.ParseInt(value, 10, bits); err == nil {
			return value
		}
	}
	return convertJavaInteger(value, bits)
}

func convertJavaInteger(value string, bits int) string {
	value = removeGroupingSeparator(javaTrimIfSpace(value))
	if !strings.Contains(value, ".") {
		if bits == 32 && (strings.HasPrefix(value, "0x") || strings.HasPrefix(value, "0X")) {
			hex := value[2:]
			if !javaHexIntPattern.MatchString(hex) {
				return "0"
			}
			n, err := strconv.ParseInt(hex, 16, 32)
			if err != nil {
				return "0"
			}
			return strconv.FormatInt(n, 10)
		}
		if !javaIntegerPattern.MatchString(value) {
			return "0"
		}
		n, err := strconv.ParseInt(value, 10, bits)
		if err != nil {
			return "0"
		}
		return strconv.FormatInt(n, 10)
	}
	unscaled, scale, ok := parseJavaBigDecimal(value)
	if !ok {
		return "0"
	}
	// BigDecimal.intValue/longValue: truncate toward zero, keep the low bits.
	// Two cases are 0 without computing 10^scale, which for an exponent like
	// 1e999999999 would not finish: a fraction below one, and a multiple of
	// 10^k = 2^k*5^k with k >= bits, whose low bits are all zero.
	if scale > 0 && scale >= len(new(big.Int).Abs(unscaled).Text(10)) || -scale >= bits {
		return "0"
	}
	integer := new(big.Int).Set(unscaled)
	if scale > 0 {
		integer.Quo(integer, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil))
	} else if scale < 0 {
		integer.Mul(integer, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-scale)), nil))
	}
	mask := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(bits)), big.NewInt(1))
	low := new(big.Int).And(integer, mask).Uint64()
	if bits == 32 {
		return strconv.FormatInt(int64(int32(uint32(low))), 10)
	}
	return strconv.FormatInt(int64(low), 10)
}

// canonicalInteger reports a value that is its own Java toString form: an
// optional minus and digits without a leading zero, and not -0.
func canonicalInteger(value string) bool {
	digits := strings.TrimPrefix(value, "-")
	if digits == "" || digits[0] == '0' && (len(digits) > 1 || len(digits) < len(value)) {
		return false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	return true
}

// canonicalPlainDecimal reports a value BigDecimal.toString writes back
// unchanged: a canonical integer, or one with a fraction, small enough for
// toString to avoid exponent notation and not a negative zero.
func canonicalPlainDecimal(value string) bool {
	integer, fraction, hasPoint := strings.Cut(value, ".")
	if !canonicalInteger(integer) && integer != "-0" {
		return false
	}
	if !hasPoint {
		return integer != "-0"
	}
	if fraction == "" {
		return false
	}
	nonzero := strings.TrimLeft(strings.TrimPrefix(integer, "-")+fraction, "0")
	for i := 0; i < len(nonzero); i++ {
		if nonzero[i] < '0' || nonzero[i] > '9' {
			return false
		}
	}
	if nonzero == "" {
		// Zero keeps its scale but loses a minus sign.
		nonzero = "0"
		if integer == "-0" {
			return false
		}
	}
	// toString switches to exponent notation below an adjusted exponent of -6.
	return len(nonzero)-len(fraction)-1 >= -6
}

// parseJavaBigDecimal parses the BigDecimal(String) grammar into an unscaled
// value and a scale.
func parseJavaBigDecimal(value string) (*big.Int, int, bool) {
	if !javaBigDecimalPattern.MatchString(value) {
		return nil, 0, false
	}
	mantissa, exponent := value, 0
	if i := strings.IndexAny(value, "eE"); i >= 0 {
		e, err := strconv.Atoi(strings.TrimPrefix(value[i+1:], "+"))
		if err != nil {
			return nil, 0, false
		}
		mantissa, exponent = value[:i], e
	}
	integer, fraction, _ := strings.Cut(mantissa, ".")
	unscaled, ok := new(big.Int).SetString(integer+fraction, 10)
	if !ok {
		return nil, 0, false
	}
	return unscaled, len(fraction) - exponent, true
}

// javaBigDecimal is StringTypeConverter.toBigDecimal followed by
// BigDecimal.toString; ok is false where the driver yields null.
func javaBigDecimal(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	if canonicalPlainDecimal(value) {
		return value, true
	}
	return convertJavaBigDecimal(value)
}

func convertJavaBigDecimal(value string) (string, bool) {
	unscaled, scale, ok := parseJavaBigDecimal(removeGroupingSeparator(value))
	if !ok {
		return "", false
	}
	sign := ""
	if unscaled.Sign() < 0 {
		sign = "-"
	}
	digits := new(big.Int).Abs(unscaled).String()
	adjusted := -scale + len(digits) - 1
	if scale == 0 {
		return sign + digits, true
	}
	if scale > 0 && adjusted >= -6 {
		if len(digits) <= scale {
			return sign + "0." + strings.Repeat("0", scale-len(digits)) + digits, true
		}
		return sign + digits[:len(digits)-scale] + "." + digits[len(digits)-scale:], true
	}
	out := sign + digits[:1]
	if len(digits) > 1 {
		out += "." + digits[1:]
	}
	out += "E"
	if adjusted >= 0 {
		out += "+"
	}
	return out + strconv.Itoa(adjusted), true
}

// plainDecimal recognizes the -?[0-9]+\.[0-9]* subset of javaDoublePattern.
func plainDecimal(value string) bool {
	value = strings.TrimPrefix(value, "-")
	point := false
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c == '.' && i > 0 && !point {
			point = true
		} else if c < '0' || c > '9' {
			return false
		}
	}
	return point
}

// javaFloating is StringTypeConverter.toDouble (bits 64) or toFloat (bits 32)
// followed by Double.toString or Float.toString.
func javaFloating(value string, bits int) string {
	value = strings.TrimFunc(removeGroupingSeparator(value), func(r rune) bool { return r <= ' ' })
	var x float64
	switch {
	case plainDecimal(value) || javaDoublePattern.MatchString(value):
		text := strings.TrimRight(value, "fFdD")
		if strings.HasSuffix(text, "Infinity") {
			x = math.Inf(1)
			if strings.HasPrefix(text, "-") {
				x = math.Inf(-1)
			}
		} else if strings.HasSuffix(text, "NaN") {
			x = math.NaN()
		} else {
			parsed, err := strconv.ParseFloat(text, bits)
			if err != nil && !isRangeError(err) {
				return javaFloatString(0, bits)
			}
			x = parsed
		}
	case javaHexDoublePattern.MatchString(value):
		parsed, err := strconv.ParseFloat(strings.TrimRight(value, "fFdD"), bits)
		if err != nil && !isRangeError(err) {
			return javaFloatString(0, bits)
		}
		x = parsed
	default:
		return javaFloatString(0, bits)
	}
	return javaFloatString(x, bits)
}

func isRangeError(err error) bool {
	numErr, ok := err.(*strconv.NumError)
	return ok && numErr.Err == strconv.ErrRange
}

// javaFloatString formats like Double.toString (bits 64) or Float.toString
// (bits 32) on JDK 19 and later, which print the shortest uniquely
// identifying digits.
func javaFloatString(x float64, bits int) string {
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
	var buf [48]byte
	out := buf[:0]
	if x < 0 {
		out = append(out, '-')
		x = -x
	}
	// Shortest digits and decimal exponent: d.ddd x 10^exp.
	var sciBuf, digitBuf [32]byte
	sci := strconv.AppendFloat(sciBuf[:0], x, 'e', -1, bits)
	e := 0
	for sci[e] != 'e' {
		e++
	}
	exp := 0
	for _, c := range sci[e+2:] {
		exp = exp*10 + int(c-'0')
	}
	if sci[e+1] == '-' {
		exp = -exp
	}
	digits := digitBuf[:0]
	for _, c := range sci[:e] {
		if c != '.' {
			digits = append(digits, c)
		}
	}
	if x >= 1e-3 && x < 1e7 {
		if exp >= 0 {
			if len(digits) <= exp+1 {
				out = append(out, digits...)
				for range exp + 1 - len(digits) {
					out = append(out, '0')
				}
				out = append(out, ".0"...)
				return string(out)
			}
			out = append(out, digits[:exp+1]...)
			out = append(out, '.')
			out = append(out, digits[exp+1:]...)
			return string(out)
		}
		out = append(out, "0."...)
		for range -exp - 1 {
			out = append(out, '0')
		}
		out = append(out, digits...)
		return string(out)
	}
	out = append(out, digits[0], '.')
	if len(digits) > 1 {
		out = append(out, digits[1:]...)
	} else {
		out = append(out, '0')
	}
	out = append(out, 'E')
	return string(strconv.AppendInt(out, int64(exp), 10))
}

// javaDate is StringTypeConverter.toDate/toTime/toDateTime: the length picks
// the layout (17 yyyyMMddHHmmssSSS, 14 yyyyMMddHHmmss, 8 yyyyMMdd,
// 9 HHmmssSSS, 6 HHmmss; anything else is null), each field is read as
// (char - '0') arithmetic, and a lenient calendar normalizes overflow. DATE
// drops the time, TIME moves to 1970-01-01. A time-only lexical read as DATE
// or DATETIME lands on the driver's current date, which is not reproducible;
// 1970-01-01 is used. Times are UTC.
func javaDate(value, dataType string) (time.Time, bool) {
	units := utf16.Encode([]rune(value))
	field := func(offset, length int) int {
		n := 0
		for i := offset; i < offset+length; i++ {
			n = n*10 + int(units[i]) - '0'
		}
		return n
	}
	year, month, day, hour, minute, second, millis := 1970, 1, 1, 0, 0, 0, 0
	switch len(units) {
	case 17:
		year, month, day = field(0, 4), field(4, 2), field(6, 2)
		hour, minute, second, millis = field(8, 2), field(10, 2), field(12, 2), field(14, 3)
	case 14:
		year, month, day = field(0, 4), field(4, 2), field(6, 2)
		hour, minute, second = field(8, 2), field(10, 2), field(12, 2)
	case 8:
		year, month, day = field(0, 4), field(4, 2), field(6, 2)
	case 9:
		hour, minute, second, millis = field(0, 2), field(2, 2), field(4, 2), field(6, 3)
	case 6:
		hour, minute, second = field(0, 2), field(2, 2), field(4, 2)
	default:
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(month), day, hour, minute, second, millis*int(time.Millisecond), time.UTC)
	switch strings.ToUpper(dataType) {
	case "DATE":
		t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	case "TIME":
		t = time.Date(1970, 1, 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
	}
	return t, true
}

// canonicalDate reports a lexical that javaDateLexical writes back unchanged:
// digits in the type's full layout (yyyyMMdd for DATE, HHmmssSSS for TIME,
// yyyyMMddHHmmssSSS otherwise) whose fields need no calendar normalization.
func canonicalDate(value, dataType string) bool {
	want := 17
	switch strings.ToUpper(dataType) {
	case "DATE":
		want = 8
	case "TIME":
		want = 9
	}
	if len(value) != want {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	field := func(offset, length int) int {
		n := 0
		for _, c := range value[offset : offset+length] {
			n = n*10 + int(c-'0')
		}
		return n
	}
	year, month, day, hour, minute, second := 1970, 1, 1, 0, 0, 0
	switch want {
	case 8:
		year, month, day = field(0, 4), field(4, 2), field(6, 2)
	case 9:
		hour, minute, second = field(0, 2), field(2, 2), field(4, 2)
	default:
		year, month, day = field(0, 4), field(4, 2), field(6, 2)
		hour, minute, second = field(8, 2), field(10, 2), field(12, 2)
	}
	t := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	return t.Year() == year && int(t.Month()) == month && t.Day() == day &&
		t.Hour() == hour && t.Minute() == minute && t.Second() == second
}

// formatJavaDate formats like DatetimeFormat for the type: the year is
// padded to four digits and never cut.
func formatJavaDate(t time.Time, dataType string) string {
	date := fmt.Sprintf("%04d%02d%02d", t.Year(), int(t.Month()), t.Day())
	clock := fmt.Sprintf("%02d%02d%02d%03d", t.Hour(), t.Minute(), t.Second(), t.Nanosecond()/int(time.Millisecond))
	switch strings.ToUpper(dataType) {
	case "DATE":
		return date
	case "TIME":
		return clock
	default:
		return date + clock
	}
}

func javaDateLexical(value, dataType string) (string, bool) {
	if canonicalDate(value, dataType) {
		return value, true
	}
	t, ok := javaDate(value, dataType)
	if !ok {
		return "", false
	}
	return formatJavaDate(t, dataType), true
}
