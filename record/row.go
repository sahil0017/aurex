package record

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// Row holds a record's values in the order of its collection's fields.
type Row []aql.Value

// A record is stored as
//
//	u8 format = 1 | a bit for each field, set if it has a value | the values
//
// with the values in the order of the schema's fields. Alter writes records again if
// it changes that. An
// INT is a zigzag varint, a DECIMAL one of its units, a FLOAT eight bytes, a BOOL one, and anything else a
// varint length and text. Conditions are tested on this form directly, so a search
// builds a Row only for the records it returns.
//
// Records used to be JSON objects. Those are still read, and take this form when
// they are next written.
const rowFormat = 1

type fieldKind byte

const (
	kText fieldKind = iota
	kInt
	kFloat
	kBool
	kDecimal fieldKind = 32 // plus the places
)

func kindOf(f *aql.Field) fieldKind {
	switch f.Type {
	case "INT":
		return kInt
	case "FLOAT":
		return kFloat
	case "BOOL":
		return kBool
	case "DECIMAL":
		return kDecimal + fieldKind(f.Places)
	}
	return kText // UUID and TIMESTAMP too
}

var errRow = errors.New("malformed record")

func (m *meta) corrupt(err error) error {
	return fmt.Errorf("%w: record in %s: %v", engine.ErrCorrupt, m.Name, err)
}

func (m *meta) encode(r Row) []byte {
	b := make([]byte, m.first, m.first+len(r)*8)
	b[0] = rowFormat
	for i, v := range r {
		if v.V == nil {
			continue
		}
		b[1+i/8] |= 1 << (i % 8)
		switch x := v.V.(type) {
		case int64:
			b = binary.AppendVarint(b, x)
		case float64:
			b = binary.LittleEndian.AppendUint64(b, math.Float64bits(x))
		case aql.Decimal:
			b = binary.AppendVarint(b, x.Units)
		case bool:
			if x {
				b = append(b, 1)
			} else {
				b = append(b, 0)
			}
		case string:
			b = append(binary.AppendUvarint(b, uint64(len(x))), x...)
		}
	}
	return b
}

// current returns a stored record in the present format.
func (m *meta) current(b []byte) ([]byte, error) {
	if len(b) >= m.first && b[0] == rowFormat {
		return b, nil
	}
	if len(b) == 0 || b[0] != '{' {
		return nil, m.corrupt(errRow)
	}
	var old map[string]aql.Value
	if err := json.Unmarshal(b, &old); err != nil {
		return nil, m.corrupt(err)
	}
	r := make(Row, len(m.Fields))
	for name, v := range old {
		i, ok := m.at[name]
		if !ok {
			return nil, m.corrupt(fmt.Errorf("unknown field %q", name))
		}
		if v, err := coerce(&m.Fields[i], v); err != nil {
			return nil, m.corrupt(err)
		} else {
			r[i] = v
		}
	}
	return m.encode(r), nil
}

// asJSON is the form records used to be stored in. Claims remember a record's
// content by a hash of it, so it must stay the same.
func (m *meta) asJSON(r Row) ([]byte, error) {
	old := make(map[string]aql.Value, len(r))
	for i, v := range r {
		if v.V != nil {
			old[m.Fields[i].Name] = v
		}
	}
	return json.Marshal(old)
}

func has(b []byte, i int) bool { return b[1+i/8]&(1<<(i%8)) != 0 }

// skip returns where the value after the one at b[at:] starts, or -1.
func skip(b []byte, at int, k fieldKind) int {
	if k >= kDecimal {
		k = kInt
	}
	switch k {
	case kInt:
		for at < len(b) {
			if at++; b[at-1] < 0x80 {
				return at
			}
		}
		return -1
	case kFloat:
		at += 8
	case kBool:
		at++
	default:
		n, w := binary.Uvarint(b[at:])
		if w <= 0 || n > uint64(len(b)-at-w) {
			return -1
		}
		return at + w + int(n)
	}
	if at > len(b) {
		return -1
	}
	return at
}

// find returns where field i's value starts, 0 if it has none, or -1 if the
// record is malformed. b must be in the present format.
func (m *meta) find(b []byte, i int) int {
	if !has(b, i) {
		return 0
	}
	at := m.first
	for j := range i {
		if has(b, j) {
			if at = skip(b, at, m.kinds[j]); at < 0 {
				return -1
			}
		}
	}
	return at
}

func intAt(b []byte, at int) (int64, bool) {
	x, n := binary.Varint(b[at:])
	return x, n > 0
}

func textAt(b []byte, at int) ([]byte, bool) {
	n, w := binary.Uvarint(b[at:])
	if w <= 0 || n > uint64(len(b)-at-w) {
		return nil, false
	}
	return b[at+w:][:n], true
}

// read decodes the value at b[at:] and returns where the next one starts.
func read(b []byte, at int, k fieldKind) (aql.Value, int, bool) {
	next := skip(b, at, k)
	if next < 0 {
		return aql.Value{}, 0, false
	}
	if k >= kDecimal {
		x, ok := intAt(b, at)
		return aql.Value{V: aql.Decimal{Units: x, Places: uint8(k - kDecimal)}}, next, ok
	}
	switch k {
	case kInt:
		x, ok := intAt(b, at)
		return aql.Value{V: x}, next, ok
	case kFloat:
		return aql.Value{V: math.Float64frombits(binary.LittleEndian.Uint64(b[at:]))}, next, true
	case kBool:
		return aql.Value{V: b[at] != 0}, next, true
	default:
		s, ok := textAt(b, at)
		return aql.Value{V: string(s)}, next, ok
	}
}

// value decodes one field of a record in the present format.
func (m *meta) value(b []byte, i int) (aql.Value, error) {
	at := m.find(b, i)
	if at == 0 {
		return aql.Value{}, nil
	}
	if at > 0 {
		if v, _, ok := read(b, at, m.kinds[i]); ok {
			return v, nil
		}
	}
	return aql.Value{}, m.corrupt(errRow)
}

func (m *meta) decode(b []byte) (Row, error) {
	b, err := m.current(b)
	if err != nil {
		return nil, err
	}
	return m.pick(make(Row, len(m.Fields)), b, nil)
}

// pick decodes the fields that are wanted, or all if want is nil, of a record in the
// present format, into r, which must be empty. The others are left without a value.
func (m *meta) pick(r Row, b []byte, want []bool) (Row, error) {
	at := m.first
	for i := range r {
		if !has(b, i) {
			continue
		}
		if want != nil && !want[i] {
			if at = skip(b, at, m.kinds[i]); at < 0 {
				return nil, m.corrupt(errRow)
			}
			continue
		}
		var ok bool
		if r[i], at, ok = read(b, at, m.kinds[i]); !ok {
			return nil, m.corrupt(errRow)
		}
	}
	if at != len(b) {
		return nil, m.corrupt(errRow)
	}
	return r, nil
}

// test evaluates a condition on a stored record in the present format.
type test = func(b []byte) (aql.Truth, error)

// compile prepares a condition. The common comparisons are done on the stored
// bytes; the rest decode the one field they need. All of them must agree with
// aql.Comparison.Eval.
func (l *lookup) compile(e aql.Expr) (test, error) { return compile(e, l.compare) }

// compile joins the tests that leaf makes of comparisons, on whatever they are done.
func compile[T any](e aql.Expr, leaf func(*aql.Comparison) (func(T) (aql.Truth, error), error)) (func(T) (aql.Truth, error), error) {
	type test = func(T) (aql.Truth, error)
	pair := func(a, b aql.Expr) (x, y test, err error) {
		if x, err = compile(a, leaf); err == nil {
			y, err = compile(b, leaf)
		}
		return
	}
	switch e := e.(type) {
	case aql.And:
		x, y, err := pair(e.L, e.R)
		return func(b T) (aql.Truth, error) {
			v, err := x(b)
			if err != nil || v == aql.False {
				return v, err
			}
			w, err := y(b)
			return min(v, w), err
		}, err
	case aql.Or:
		x, y, err := pair(e.L, e.R)
		return func(b T) (aql.Truth, error) {
			v, err := x(b)
			if err != nil || v == aql.True {
				return v, err
			}
			w, err := y(b)
			return max(v, w), err
		}, err
	case aql.Not:
		x, err := compile(e.X, leaf)
		return func(b T) (aql.Truth, error) {
			v, err := x(b)
			return -v, err
		}, err
	}
	c, ok := e.(*aql.Comparison)
	if !ok {
		return nil, fmt.Errorf("unhandled condition %T", e)
	}
	return leaf(c)
}

func (l *lookup) compare(c *aql.Comparison) (test, error) {
	if aql.IsCalc(c.Field) || aql.IsCalc(c.Other) {
		a, err := l.reader(c.Field)
		if err != nil {
			return nil, err
		}
		if c.Other == "" {
			return func(b []byte) (aql.Truth, error) {
				v, err := a(b)
				return c.Test(v), err
			}, nil
		}
		o, err := l.reader(c.Other)
		return func(b []byte) (aql.Truth, error) {
			v, err := a(b)
			if err != nil {
				return aql.Unknown, err
			}
			w, err := o(b)
			return c.TestBoth(v, w), err
		}, err
	}
	p, err := l.path(c.Field)
	if err != nil {
		return nil, err
	}
	m, i := l.t.meta, p.at
	read := func(p *path, b []byte) (aql.Value, error) {
		v, err := m.value(b, p.at)
		if err == nil && p.next != nil {
			v, err = p.follow(v)
		}
		return v, err
	}
	if c.Other != "" {
		q, err := l.path(c.Other)
		return func(b []byte) (aql.Truth, error) {
			v, err := read(p, b)
			if err != nil {
				return aql.Unknown, err
			}
			w, err := read(q, b)
			return c.TestBoth(v, w), err
		}, err
	}
	if p.next == nil && c.List == nil {
		if n, ok := c.Value.V.(int64); ok && m.kinds[i] == kInt {
			if t := m.testInt(i, c.Op, n); t != nil {
				return t, nil
			}
		}
		if d, ok := c.Value.V.(aql.Decimal); ok && m.kinds[i] == kDecimal+fieldKind(d.Places) {
			if t := m.testInt(i, c.Op, d.Units); t != nil {
				return t, nil
			}
		}
		if s, ok := c.Value.V.(string); ok && m.kinds[i] == kText && (c.Op == "=" || c.Op == "!=") {
			return m.testText(i, []byte(s), c.Op == "="), nil
		}
	}
	return func(b []byte) (aql.Truth, error) {
		v, err := m.value(b, i) // as read does, but this is done for every record
		if err == nil && p.next != nil {
			v, err = p.follow(v)
		}
		if err != nil {
			return aql.Unknown, err
		}
		return c.Test(v), nil
	}, nil
}

func (m *meta) testInt(i int, op string, n int64) test {
	lo, hi, in, out := n, n, aql.True, aql.False
	switch op {
	case "=":
	case "!=":
		in, out = out, in
	case "<=":
		lo = math.MinInt64
	case ">=":
		hi = math.MaxInt64
	case ">":
		lo, in, out = math.MinInt64, out, in
	case "<":
		hi, in, out = math.MaxInt64, out, in
	default:
		return nil
	}
	return func(b []byte) (aql.Truth, error) {
		at := m.find(b, i)
		if at == 0 {
			return aql.Unknown, nil
		}
		if at > 0 {
			if x, ok := intAt(b, at); ok {
				if lo <= x && x <= hi {
					return in, nil
				}
				return out, nil
			}
		}
		return aql.Unknown, m.corrupt(errRow)
	}
}

func (m *meta) testText(i int, s []byte, equal bool) test {
	in, out := aql.True, aql.False
	if !equal {
		in, out = out, in
	}
	return func(b []byte) (aql.Truth, error) {
		at := m.find(b, i)
		if at == 0 {
			return aql.Unknown, nil
		}
		if at > 0 {
			if x, ok := textAt(b, at); ok {
				if bytes.Equal(x, s) {
					return in, nil
				}
				return out, nil
			}
		}
		return aql.Unknown, m.corrupt(errRow)
	}
}
