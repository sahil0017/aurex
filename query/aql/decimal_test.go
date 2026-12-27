package aql

import (
	"math/big"
	"math/rand"
	"testing"
)

func TestDecimalText(t *testing.T) {
	for in, want := range map[string]string{
		"0": "0", "-0.05": "-0.05", "12.50": "12.50", "007.1": "7.1", "-3": "-3", "0.000000000000000001": "0.000000000000000001",
		"999999999999999999": "999999999999999999",
	} {
		if d, ok := ParseDecimal(in); !ok || d.String() != want {
			t.Errorf("%s: got %v, %v", in, d, ok)
		}
	}
	for _, bad := range []string{"", "-", ".", "1.", ".5", "1e3", "+1", "--1", "1.2.3", " 1", "1000000000000000000", "0.0000000000000000001", "NaN", "-+1"} {
		if d, ok := ParseDecimal(bad); ok {
			t.Errorf("%q was read as %v", bad, d)
		}
	}
	for _, f := range []float64{0.1, 19.99, -1234567.89, 1e14} {
		if d, err := ToDecimal(Value{f}); err != nil || d.Float() != f {
			t.Error(f, d, err)
		}
	}
	for _, v := range []any{1234567890123456.78, 1e300, 1e-300, "x", true, int64(1e18)} {
		if d, err := ToDecimal(Value{v}); err == nil {
			t.Errorf("%v became %v", v, d)
		}
	}
}

func TestDecimalAgainstBig(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	random := func() Decimal {
		return Decimal{rng.Int63n(tens[rng.Intn(19)]) * int64(1-2*rng.Intn(2)), uint8(rng.Intn(MaxDigits + 1))}
	}
	rat := func(d Decimal) *big.Rat { return big.NewRat(d.Units, tens[d.Places]) }
	for range 200_000 {
		a, b := random(), random()
		if rng.Intn(4) == 0 {
			b, _ = a.To(b.Places)
		}
		if c, ok := Compare(Value{a}, Value{b}); !ok || c != rat(a).Cmp(rat(b)) {
			t.Fatalf("%v and %v compare as %d", a, b, c)
		}
		if d, ok := a.To(b.Places); ok != (rat(d).Cmp(rat(a)) == 0) && ok {
			t.Fatalf("%v with %d places became %v", a, b.Places, d)
		} else if ok && rat(d).Cmp(rat(a)) != 0 {
			t.Fatal(a, d)
		}
		if back, ok := ParseDecimal(a.String()); !ok || back != a {
			t.Fatalf("%v read back as %v", a, back)
		}
	}
}
