package aql

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Value is a literal: nil, bool, int64, float64 or string. One read from a DECIMAL field
// is a Decimal.
type Value struct{ V any }

func (v Value) MarshalJSON() ([]byte, error) {
	if f, ok := v.V.(float64); ok { // keep floats distinguishable from integers
		return []byte(floatString(f)), nil
	}
	return json.Marshal(v.V)
}

func (v *Value) UnmarshalJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var x any
	if err := d.Decode(&x); err != nil {
		return err
	}
	switch x := x.(type) {
	case nil, bool, string:
		v.V = x
	case json.Number:
		n, err := parseNumber(string(x))
		if err != nil {
			return err
		}
		v.V = n
	default:
		return fmt.Errorf("unsupported value %s", b)
	}
	return nil
}

func parseNumber(s string) (any, error) {
	if !strings.ContainsAny(s, ".eE") {
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err
}

func floatString(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".e") {
		s += ".0"
	}
	return s
}

// String renders the value as an AQL literal.
func (v Value) String() string {
	switch x := v.V.(type) {
	case nil:
		return "NULL"
	case string:
		return Quote(x)
	case float64:
		return floatString(x)
	default:
		return fmt.Sprint(x)
	}
}

// Key is the values of a primary key of several fields, as they would be written in a
// reference to the record: 7, "x".
type Key string

func (k Key) String() string { return string(k) }

// KeyOf makes one value of those of a primary key, which is the value itself if there is
// only one.
func KeyOf(vs ...Value) Value {
	if len(vs) == 1 {
		return vs[0]
	}
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = v.String()
	}
	return Value{Key(strings.Join(out, ", "))}
}

// KeyValues undoes KeyOf.
func KeyValues(v Value) (out []Value, err error) {
	k, ok := v.V.(Key)
	if !ok {
		return []Value{v}, nil
	}
	toks, err := lex(string(k))
	if err != nil {
		return nil, err
	}
	p := &parser{text: string(k), toks: toks}
	defer func() {
		if r := recover(); r != nil {
			f, ok := r.(failure)
			if !ok {
				panic(r)
			}
			out, err = nil, f.err
		}
	}()
	for {
		if out = append(out, p.literal()); !p.punct(",") {
			return out, nil
		}
	}
}

func Quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// Name renders an identifier, quoted only if it needs to be.
func Name(s string) string {
	if s != "" && !digit(s[0]) {
		i := 0
		for i < len(s) && wordByte[s[i]] {
			i++
		}
		if i == len(s) {
			return s
		}
	}
	if toks, err := lex(s); err == nil && len(toks) == 2 && toks[0].kind == ident && toks[0].text == s {
		return s
	}
	return Quote(s)
}

// Compare orders two values. ok is false if they are not comparable.
func Compare(a, b Value) (c int, ok bool) {
	if x, ok := a.V.(Decimal); ok {
		y, err := ToDecimal(b)
		return x.compare(y), err == nil
	}
	if _, ok := b.V.(Decimal); ok {
		c, ok := Compare(b, a)
		return -c, ok
	}
	switch x := a.V.(type) {
	case int64:
		switch y := b.V.(type) {
		case int64:
			return cmp(x, y), true
		case float64:
			return cmp(float64(x), y), true
		}
	case float64:
		switch y := b.V.(type) {
		case int64:
			return cmp(x, float64(y)), true
		case float64:
			return cmp(x, y), true
		}
	case string:
		if y, ok := b.V.(string); ok {
			return strings.Compare(x, y), true
		}
	case bool:
		if y, ok := b.V.(bool); ok {
			n := map[bool]int{true: 1}
			return cmp(n[x], n[y]), true
		}
	}
	return 0, false
}

func cmp[T int | int64 | float64](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Equal reports whether two values are the same, treating 1 and 1.0 as equal.
func Equal(a, b Value) bool {
	if a.V == nil || b.V == nil {
		return a.V == nil && b.V == nil
	}
	c, ok := Compare(a, b)
	return ok && c == 0
}

// ParseTime accepts RFC 3339, or a date with an optional time, taken as UTC.
func ParseTime(s string) (time.Time, error) {
	for _, f := range []string{time.RFC3339Nano, "2006-01-02", "2006-01-02 15:04", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(f, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot read %q as a time; use 2026-01-31 or 2026-01-31T09:00:00Z", s)
}
