package aql

import (
	"fmt"
	"math/bits"
	"strconv"
	"strings"
)

// MaxDigits is the most digits a DECIMAL can have, including those after the point.
const MaxDigits = 18

// Decimal is an exact number: Units / 10^Places. Places is at most MaxDigits.
type Decimal struct {
	Units  int64
	Places uint8
}

var tens = func() (t [MaxDigits + 1]int64) {
	t[0] = 1
	for i := 1; i < len(t); i++ {
		t[i] = t[i-1] * 10
	}
	return
}()

// ParseDecimal reads a number such as -12.50, exactly. It does not accept exponents.
func ParseDecimal(s string) (Decimal, bool) {
	digits, neg := strings.CutPrefix(s, "-")
	whole, part, point := strings.Cut(digits, ".")
	all := whole + part
	if whole == "" || point && part == "" || strings.Trim(all, "0123456789") != "" || len(part) > MaxDigits {
		return Decimal{}, false
	}
	n, err := strconv.ParseInt(all, 10, 64)
	if err != nil || n >= tens[MaxDigits] {
		return Decimal{}, false
	}
	if neg {
		n = -n
	}
	return Decimal{n, uint8(len(part))}, true
}

// Shortest removes zeros at the end of the fraction.
func (d Decimal) Shortest() Decimal {
	for d.Places > 0 && d.Units%10 == 0 {
		d.Units, d.Places = d.Units/10, d.Places-1
	}
	return d
}

// To writes the number with other places. ok is false if digits would be lost.
func (d Decimal) To(places uint8) (out Decimal, ok bool) {
	if d.Places > places {
		by := tens[d.Places-places]
		return Decimal{d.Units / by, places}, d.Units%by == 0
	}
	by := tens[places-d.Places]
	n := d.Units * by
	return Decimal{n, places}, n/by == d.Units && n < tens[MaxDigits] && n > -tens[MaxDigits]
}

func (d Decimal) String() string {
	s := strconv.FormatUint(size(d.Units), 10)
	if p := int(d.Places); p > 0 {
		if len(s) <= p {
			s = strings.Repeat("0", p+1-len(s)) + s
		}
		s = s[:len(s)-p] + "." + s[len(s)-p:]
	}
	if d.Units < 0 {
		return "-" + s
	}
	return s
}

// Float is the nearest FLOAT.
func (d Decimal) Float() float64 {
	f, _ := strconv.ParseFloat(d.String(), 64)
	return f
}

// MarshalJSON writes text, because many readers of JSON would round a number.
func (d Decimal) MarshalJSON() ([]byte, error) { return []byte(`"` + d.String() + `"`), nil }

func size(n int64) uint64 {
	if n < 0 {
		return -uint64(n)
	}
	return uint64(n)
}

func (d Decimal) compare(e Decimal) int {
	if d.Places == e.Places || (d.Units < 0) != (e.Units < 0) {
		return cmp(d.Units, e.Units)
	}
	places := max(d.Places, e.Places)
	dh, dl := bits.Mul64(size(d.Units), uint64(tens[places-d.Places]))
	eh, el := bits.Mul64(size(e.Units), uint64(tens[places-e.Places]))
	c := 0
	switch {
	case dh < eh || dh == eh && dl < el:
		c = -1
	case dh > eh || dl > el:
		c = 1
	}
	if d.Units < 0 {
		return -c
	}
	return c
}

// ToDecimal makes an exact number of a literal. A FLOAT is taken as it is written, which
// is safe for up to 15 digits.
func ToDecimal(v Value) (Decimal, error) {
	switch x := v.V.(type) {
	case Decimal:
		return x, nil
	case int64:
		if x < tens[MaxDigits] && x > -tens[MaxDigits] {
			return Decimal{Units: x}, nil
		}
	case float64:
		s := strconv.FormatFloat(x, 'f', -1, 64)
		if d, ok := ParseDecimal(s); ok && size(d.Shortest().Units) < 1e15 {
			return d, nil
		}
		return Decimal{}, fmt.Errorf("%s has too many digits to be exact; put it in quotes", v)
	case string:
		if d, ok := ParseDecimal(x); ok {
			return d, nil
		}
	}
	return Decimal{}, fmt.Errorf("%s is not a number with at most %d digits", v, MaxDigits)
}

// TypeName is the field's type as written in a schema.
func (f *Field) TypeName() string {
	if f.Type == "DECIMAL" {
		return fmt.Sprintf("DECIMAL(%d,%d)", f.Digits, f.Places)
	}
	return f.Type
}
