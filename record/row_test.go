package record

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

func val(v any) aql.Value { return aql.Value{V: v} }

// wide has more than eight fields, so that the bits for them need two bytes.
var wide = func() []aql.Field {
	fs := []aql.Field{{Name: "id", Type: "INT", PrimaryKey: true}}
	for i, t := range []string{"INT", "FLOAT", "BOOL", "TEXT", "UUID", "TIMESTAMP", "TEXT", "INT", "BOOL", "FLOAT"} {
		fs = append(fs, aql.Field{Name: fmt.Sprintf("f%d", i), Type: t})
	}
	return fs
}()

func randomValue(r *rand.Rand, typ string) aql.Value {
	pick := func(vs ...any) aql.Value { return val(vs[r.Intn(len(vs))]) }
	switch typ {
	case "INT":
		return pick(int64(0), int64(1), int64(-1), int64(63), int64(64), int64(-65), int64(math.MaxInt64), int64(math.MinInt64), int64(r.Intn(500)))
	case "FLOAT":
		return pick(0.0, math.Copysign(0, -1), 0.5, -2.0, 1e300, 5e-324, float64(r.Intn(9)))
	case "BOOL":
		return pick(true, false)
	case "UUID":
		return pick("00000000-0000-0000-0000-000000000000", "ffffffff-ffff-ffff-ffff-ffffffffffff")
	case "TIMESTAMP":
		return pick("2026-01-31T00:00:00.000000000Z", "1999-12-31T23:59:59.123456789Z")
	}
	return pick("", "a", "ab", "é", "<&>\u2028", `"`, strings.Repeat("x", 127), strings.Repeat("y", 128), strings.Repeat("z", 9000))
}

func randomRow(r *rand.Rand) Row {
	out := Row{val(int64(r.Intn(1000)))}
	for _, f := range wide[1:] {
		if r.Intn(4) == 0 {
			out = append(out, aql.Value{})
		} else {
			out = append(out, randomValue(r, f.Type))
		}
	}
	return out
}

func TestStoredForm(t *testing.T) {
	m := newMeta(Schema{Name: "wide", Fields: wide})
	r := rand.New(rand.NewSource(1))
	for range 5000 {
		row := randomRow(r)
		b := m.encode(row)
		got, err := m.decode(b)
		if err != nil || fmt.Sprint(got) != fmt.Sprint(row) || !reflect.DeepEqual(got, row) {
			t.Fatalf("%v became %v (%v)", row, got, err)
		}
		old, err := m.asJSON(row)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := m.decode(old); err != nil || fmt.Sprint(got) != fmt.Sprint(row) {
			t.Fatalf("from JSON, %v became %v (%v)", row, got, err)
		}
		for i := range row {
			if v, err := m.value(b, i); err != nil || !reflect.DeepEqual(v, row[i]) {
				t.Fatalf("field %d of %v is %v (%v)", i, row, v, err)
			}
		}
		// Damage is an error or another valid record, never a panic.
		bad := append([]byte(nil), b[:min(len(b), 200)]...)
		switch r.Intn(3) {
		case 0:
			bad = bad[:r.Intn(len(bad))]
		case 1:
			bad[r.Intn(len(bad))] ^= 1 << r.Intn(8)
		default:
			bad = append(bad, 0)
		}
		if _, err := m.decode(bad); err != nil && !errors.Is(err, engine.ErrCorrupt) {
			t.Fatal(err)
		}
		if c, err := m.current(bad); err == nil {
			for i := range row {
				_, _ = m.value(c, i)
				_, _ = m.testInt(i, "=", 1)(c)
				_, _ = m.testText(i, []byte("a"), true)(c)
			}
		}
	}
}

// Conditions are tested on stored records by code of their own, which must agree
// with the plain meaning of a condition.
func TestConditionsOnStoredForm(t *testing.T) {
	m := newMeta(Schema{Name: "wide", Fields: wide})
	l := newLookup(&table{meta: m})
	r := rand.New(rand.NewSource(2))
	var cond func(depth int) aql.Expr
	cond = func(depth int) aql.Expr {
		if depth > 0 {
			switch r.Intn(5) {
			case 0:
				return aql.And{L: cond(depth - 1), R: cond(depth - 1)}
			case 1:
				return aql.Or{L: cond(depth - 1), R: cond(depth - 1)}
			case 2:
				return aql.Not{X: cond(depth - 1)}
			}
		}
		f := wide[r.Intn(len(wide))]
		ops := []string{"=", "!=", "<", "<=", ">", ">=", "IS NULL"}
		if f.Type == "TEXT" {
			ops = append(ops, "CONTAINS", "STARTS WITH", "ENDS WITH")
		}
		c := &aql.Comparison{Field: f.Name, Op: ops[r.Intn(len(ops))], Value: randomValue(r, f.Type)}
		if f.Type == "INT" && r.Intn(4) == 0 {
			c.Value = val(float64(r.Intn(100)) + 0.5)
		}
		if r.Intn(15) == 0 {
			c.Value = aql.Value{}
		}
		return c
	}
	seen := map[aql.Truth]int{}
	for range 20000 {
		row, e := randomRow(r), cond(2)
		ok, err := l.compile(e)
		if err != nil {
			t.Fatal(err)
		}
		want := e.Eval(func(f string) aql.Value { return row[m.at[f]] })
		if got, err := ok(m.encode(row)); err != nil || got != want {
			t.Fatalf("%s on %v is %v, want %v (%v)", e, row, got, want, err)
		}
		seen[want]++
	}
	if len(seen) != 3 || seen[aql.True] < 1000 {
		t.Fatalf("this tested too little: %v", seen)
	}
}

// Records written as JSON, by earlier versions, work together with present ones, and
// keep the revision by which claims know them.
func TestRecordsStoredAsJSON(t *testing.T) {
	db, err := engine.Open("db", engine.Options{FS: vfs.NewMem()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = db.Update(func(tx *engine.Tx) error {
		if err := kv.Init(tx); err != nil {
			return err
		}
		if err := Create(tx, aql.CreateCollection{Name: "wide", Fields: wide}); err != nil {
			return err
		}
		if err := CreateIndex(tx, aql.CreateIndex{Name: "x", Collection: "wide", Fields: []string{"f0"}}); err != nil {
			return err
		}
		tb, err := open(tx, Main, "wide")
		if err != nil {
			return err
		}
		r := rand.New(rand.NewSource(3))
		revs := map[int]string{}
		for i := range 300 {
			row := randomRow(r)
			row[0] = val(int64(i))
			old, err := json.Marshal(func() map[string]aql.Value {
				out := map[string]aql.Value{}
				for j, v := range row {
					if v.V != nil {
						out[wide[j].Name] = v
					}
				}
				return out
			}())
			if err != nil {
				return err
			}
			sum := sha256.Sum256(old)
			revs[i] = hex.EncodeToString(sum[:16])
			if err := tb.store(nil, row); err != nil {
				return err
			}
			if i%2 == 0 {
				if err := tb.c.c.Put(tb.key(row[0]), old); err != nil {
					return err
				}
			}
		}
		same := func() {
			t.Helper()
			for i, want := range revs {
				_, _, rev, ok, err := Get(tx, Main, aql.RecordRef{Collection: "wide", Key: val(int64(i))})
				if err != nil || !ok || rev != want {
					t.Fatalf("record %d has revision %s, want %s (%v)", i, rev, want, err)
				}
			}
			if err := Check(tx); err != nil {
				t.Fatal(err)
			}
		}
		same()
		_, rows, err := Find(tx, Main, aql.Find{Collection: "wide", Where: &aql.Comparison{Field: "f0", Op: ">=", Value: val(int64(-100))}})
		if err != nil {
			return err
		}
		want := 0
		if err := tb.c.Each(nil, nil, func(_, b []byte) error {
			row, err := tb.decode(b)
			if n, ok := row[1].V.(int64); ok && n >= -100 {
				want++
			}
			return err
		}); err != nil {
			return err
		}
		if len(rows) != want || want == 0 {
			t.Fatalf("found %d of %d", len(rows), want)
		}
		// Rewriting a record without changing it moves it to the present form.
		if _, err := Update(tx, Main, aql.Update{Collection: "wide", Set: map[string]aql.Value{}}); err != nil {
			return err
		}
		same()
		return tb.c.Each(nil, nil, func(_, b []byte) error {
			if b[0] != rowFormat {
				t.Fatal("still JSON")
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}
