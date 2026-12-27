package aql

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A statement with parameters means the same as one with the values written out.
func TestParameters(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, c := range []struct {
		with string
		args []any
		same string
	}{
		{`REMEMBER $1.$2 = $3 CONFIDENCE $4`, []any{"Acme; DROP", `a"b`, "'x\" OR TRUE", 1}, `REMEMBER "Acme; DROP"."a""b" = "'x"" OR TRUE" CONFIDENCE 1`},
		{`FIND id IN c WHERE a = $a AND b IN ($b, $a) LIMIT $n`, []any{map[string]any{"a": -5, "b": 2.0, "n": uint8(3)}}, `FIND id IN c WHERE a = -5 AND b IN (2.0, -5) LIMIT 3`},
		{`INSERT INTO c {a: $1, b: $2, c: $3, d: $4}`, []any{nil, true, false, math.MinInt64}, `INSERT INTO c {a: NULL, b: TRUE, c: FALSE, d: -9223372036854775808}`},
		{`RECALL * NEAR $1 VALID AT $2`, []any{[]float32{1, -0.5}, at}, `RECALL * NEAR [1, -0.5] VALID AT "2026-01-02T03:04:05Z"`},
		{`EMBED k1 AS $v; IMPACT c($k)`, []any{map[string]any{"v": []any{json.Number("1"), 2.5}, "k": "x"}}, `EMBED k1 AS [1, 2.5]; IMPACT c("x")`},
		{`REMEMBER a.b = $1; REMEMBER a.c = $1 -- $2`, []any{1e300}, `REMEMBER a.b = 1e300; REMEMBER a.c = 1e300`},
		{`REMEMBER a.b = "$1"`, nil, `REMEMBER a.b = '$1'`},
	} {
		want, err := Parse(c.same)
		if err != nil {
			t.Fatal(err)
		}
		args, err := NewArgs(c.args...)
		if err != nil {
			t.Fatal(err)
		}
		check := func(args Args) {
			t.Helper()
			if got, err := ParseWith(c.with, args); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s\ngot  %+v, %v\nwant %+v", c.with, got, err, want)
			}
		}
		check(args)
		// The same after being sent as JSON.
		b, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		var sent Args
		if err := json.Unmarshal(b, &sent); err != nil {
			t.Fatal(err)
		}
		check(sent)
	}
	var list Args
	if err := json.Unmarshal([]byte(`["x", 9223372036854775807, [1, 2]]`), &list); err != nil ||
		!reflect.DeepEqual(list, Args{"1": Value{"x"}, "2": Value{int64(math.MaxInt64)}, "3": []float32{1, 2}}) {
		t.Errorf("%v %v", list, err)
	}
}

func TestParameterErrors(t *testing.T) {
	for _, c := range []struct {
		text string
		args []any
		want string
	}{
		{`WHY $1`, nil, "column 5: no value was given for $1"},
		{`HELP`, []any{1}, "do not use"},
		{`$1`, []any{"HELP"}, "expected a statement"},                // never a keyword
		{`RECALL a WHERE b = 1 $1 c = 2`, []any{"OR"}, "expected ;"}, // nor an operator
		{`RECALL $1`, []any{nil}, "a subject"},                       // nor NULL a name
		{`RECALL a WHERE b = $1`, []any{nil}, "use IS NULL"},         // as when written out
		{`REMEMBER a.b = $1`, []any{[]float32{1}}, "expected a quoted string"},
		{`RECALL a LIMIT $1`, []any{"5"}, "positive whole number"},
		{`REMEMBER a.b = $`, nil, "unexpected"},
		{`REMEMBER a.b = $1`, []any{math.NaN()}, "NaN"},
		{`REMEMBER a.b = $1`, []any{uint64(1 << 63)}, "too large"},
		{`REMEMBER a.b = $1`, []any{"\x00"}, "NUL"},
		{`REMEMBER a.b = $1`, []any{struct{}{}}, "cannot use"},
		{`RECALL * NEAR $1`, []any{[]float32{}}, "1 to 8192"},
		{`RECALL * NEAR $1`, []any{[]any{"x"}}, "only of numbers"},
		{`RECALL * NEAR $1`, []any{[]float64{1e300}}, "only of numbers"},
		{`HELP`, []any{map[string]any{"a b": 1}}, "cannot name"},
	} {
		args, err := NewArgs(c.args...)
		if err == nil {
			_, err = ParseWith(c.text, args)
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.text, err, c.want)
		}
	}
}
