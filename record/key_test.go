package record

import (
	"bytes"
	"math"
	"math/rand"
	"slices"
	"testing"

	"github.com/sahil0017/aurex/query/aql"
)

func TestShortIntegers(t *testing.T) {
	ns := []int64{math.MinInt64, math.MinInt64 + 1, math.MaxInt64 - 1, math.MaxInt64}
	for shift := range 63 {
		for d := int64(-2); d <= 2; d++ {
			ns = append(ns, 1<<shift+d, -(1<<shift)+d)
		}
	}
	for n := int64(-300); n <= 300; n++ {
		ns = append(ns, n)
	}
	for range 2000 {
		ns = append(ns, int64(rand.Uint64())>>rand.Intn(64))
	}
	slices.Sort(ns)
	ns = slices.Compact(ns)
	var last []byte
	for _, n := range ns {
		b := appendShort(nil, n)
		if bytes.Compare(last, b) >= 0 || bytes.HasPrefix(b, last) && last != nil {
			t.Fatalf("%d is % x, after % x", n, b, last)
		}
		if b[0] < 8 || shortSize(b[0]) != len(b) || len(b) > 9 {
			t.Fatalf("%d is % x, whose size is read as %d", n, b, shortSize(b[0]))
		}
		last = b
	}
	for n, want := range map[int64]int{0: 1, 111: 1, 112: 2, -1: 1, -112: 1, -113: 2, 255: 2, 256: 3, 1e6: 4} {
		if got := len(appendShort(nil, n)); got != want {
			t.Errorf("%d takes %d bytes, not %d", n, got, want)
		}
	}
}

func TestPrimaryKeyInEntry(t *testing.T) {
	types := []string{"INT", "FLOAT", "BOOL", "DECIMAL", "TEXT"}
	random := func(kind string) aql.Value {
		if rand.Intn(5) == 0 {
			return aql.Value{}
		}
		n := int64(rand.Uint64()) >> rand.Intn(64)
		switch kind {
		case "INT":
			return aql.Value{V: n}
		case "FLOAT":
			return aql.Value{V: float64(n) / 3}
		case "BOOL":
			return aql.Value{V: n%2 == 0}
		case "DECIMAL":
			return aql.Value{V: aql.Decimal{Units: n, Places: 2}}
		}
		return aql.Value{V: string(bytes.Repeat([]byte{'a' + byte(n&7)}, rand.Intn(200)))}
	}
	for range 5000 {
		s := Schema{Format: rand.Intn(2)}
		var columns []int
		var r Row
		for i := range 1 + rand.Intn(4) {
			kind := types[rand.Intn(len(types))]
			s.Fields = append(s.Fields, aql.Field{Name: string(rune('a' + i)), Type: kind})
			columns = append(columns, i)
			r = append(r, random(kind))
		}
		m := newMeta(s)
		k := m.key(aql.Value{V: int64(rand.Uint64()) >> rand.Intn(64)})
		if rand.Intn(2) == 0 {
			k = m.key(aql.Value{V: "text"[:rand.Intn(5)]})
		}
		e := append(m.entry(columns, r), k...)
		if got := m.primaryIn(columns, e); !bytes.Equal(got, k) {
			t.Fatalf("%v %v: % x in % x, not % x", s, r, got, e, k)
		}
		for n := range len(e) { // must not panic
			m.primaryIn(columns, e[:n])
		}
	}
}
