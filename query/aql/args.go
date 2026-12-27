package aql

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Args holds the values of parameters such as $1 and $name, by name. Each is a Value
// or, for an embedding, a []float32.
type Args map[string]any

// MaxEmbedding is the most numbers in an embedding.
const MaxEmbedding = 8192

// NewArgs makes parameters from Go values, for $1, $2 and so on. A single
// map[string]any gives them names instead. Args are returned as they are.
func NewArgs(args ...any) (Args, error) {
	if len(args) == 0 {
		return nil, nil
	}
	if len(args) == 1 {
		switch m := args[0].(type) {
		case Args:
			return m, nil
		case map[string]any:
			out := make(Args, len(m))
			for name, v := range m {
				if err := out.set(name, v); err != nil {
					return nil, err
				}
			}
			return out, nil
		}
	}
	out := make(Args, len(args))
	for i, v := range args {
		if err := out.set(strconv.Itoa(i+1), v); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (a Args) set(name string, v any) error {
	if name == "" || paramEnd(name, 0) != len(name) {
		return fmt.Errorf("%q cannot name a parameter; use only letters, digits and _", name)
	}
	x, err := argument(v)
	if err != nil {
		return fmt.Errorf("parameter $%s: %w", name, err)
	}
	a[name] = x
	return nil
}

func argument(v any) (any, error) {
	switch x := v.(type) {
	case Value:
		return argument(x.V)
	case nil, bool, int64:
		return Value{x}, nil
	case int:
		return Value{int64(x)}, nil
	case int8:
		return Value{int64(x)}, nil
	case int16:
		return Value{int64(x)}, nil
	case int32:
		return Value{int64(x)}, nil
	case uint8:
		return Value{int64(x)}, nil
	case uint16:
		return Value{int64(x)}, nil
	case uint32:
		return Value{int64(x)}, nil
	case uint:
		return argument(uint64(x))
	case uint64:
		if x > math.MaxInt64 {
			return nil, fmt.Errorf("%d is too large", x)
		}
		return Value{int64(x)}, nil
	case float32:
		return argument(float64(x))
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return nil, fmt.Errorf("%v is not a number AQL can hold", x)
		}
		return Value{x}, nil
	case json.Number:
		n, err := parseNumber(string(x))
		if err != nil {
			return nil, fmt.Errorf("%s is out of range", x)
		}
		return Value{n}, nil
	case Decimal:
		return Value{x.String()}, nil // text is read exactly
	case string:
		if !utf8.ValidString(x) || strings.IndexByte(x, 0) >= 0 {
			return nil, fmt.Errorf("text must be valid UTF-8 without NUL characters")
		}
		return Value{x}, nil
	case time.Time:
		return Value{x.UTC().Format(time.RFC3339Nano)}, nil
	case []float32:
		return vector(len(x), func(i int) (float64, bool) { return float64(x[i]), true })
	case []float64:
		return vector(len(x), func(i int) (float64, bool) { return x[i], true })
	case []any:
		return vector(len(x), func(i int) (float64, bool) {
			a, err := argument(x[i])
			v, _ := a.(Value)
			switch n := v.V.(type) {
			case int64:
				return float64(n), err == nil
			case float64:
				return n, err == nil
			}
			return 0, false
		})
	}
	return nil, fmt.Errorf("cannot use a %T", v)
}

func vector(n int, at func(int) (float64, bool)) (any, error) {
	if n == 0 || n > MaxEmbedding {
		return nil, fmt.Errorf("an embedding needs 1 to %d numbers, and this has %d", MaxEmbedding, n)
	}
	out := make([]float32, n)
	for i := range out {
		f, ok := at(i)
		if out[i] = float32(f); !ok || math.IsInf(float64(out[i]), 0) || math.IsNaN(f) {
			return nil, fmt.Errorf("a list must be an embedding, made only of numbers")
		}
	}
	return out, nil
}

// UnmarshalJSON reads a list, for $1, $2 and so on, or an object with names.
func (a *Args) UnmarshalJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return err
	}
	var err error
	switch x := v.(type) {
	case nil:
		*a = nil
	case []any:
		*a = make(Args, len(x))
		for i, v := range x {
			if err = a.set(strconv.Itoa(i+1), v); err != nil {
				break
			}
		}
	case map[string]any:
		*a, err = NewArgs(x)
	default:
		err = fmt.Errorf("parameters must be a list or an object")
	}
	return err
}

func paramEnd(s string, i int) int {
	for i < len(s) && s[i] < utf8.RuneSelf && wordByte[s[i]] {
		i++
	}
	return i
}

// fill puts values in place of parameters. A value becomes a single token that is never
// a keyword, so it cannot change what the statements mean.
func fill(text string, toks []token, args Args) error {
	used := map[string]bool{}
	for i := range toks {
		t := &toks[i]
		if t.kind != param {
			continue
		}
		a, ok := args[t.text]
		if !ok {
			return errAt(text, int(t.pos), "no value was given for $"+t.text)
		}
		used[t.text] = true
		v, ok := a.(Value)
		if !ok {
			t.kind = list
			continue
		}
		switch x := v.V.(type) {
		case string:
			t.text, t.kind = x, str
		case int64:
			t.text, t.kind = strconv.FormatInt(x, 10), number
		case float64:
			t.text, t.kind = floatString(x), number
		default:
			t.text, t.kind = strings.ToUpper(v.String()), constant
		}
	}
	for name := range args {
		if !used[name] {
			return fmt.Errorf("a value was given for $%s, which the statements do not use", name)
		}
	}
	return nil
}
