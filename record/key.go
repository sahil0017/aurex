package record

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/bits"

	"github.com/sahil0017/aurex/query/aql"
)

// keyFormat is the Format of new collections. Those made before it have 0, for ever,
// since every key they hold would change. It decides how integers are written in keys:
// always in nine bytes, or in as few as they need.
const keyFormat = 1

// key encodes a primary key so that byte order is value order.
func (s *Schema) key(v aql.Value) []byte {
	n, ok := v.V.(int64)
	switch {
	case !ok:
		s := v.V.(string)
		return append(append(make([]byte, 0, 1+len(s)), 's'), s...)
	case s.Format >= 1:
		return appendShort(make([]byte, 0, 10), n)
	}
	return binary.BigEndian.AppendUint64(append(make([]byte, 0, 10), 'i'), uint64(n)^1<<63)
}

// keyOf encodes the primary key of a record.
func (m *meta) keyOf(r Row) []byte {
	if m.pk >= 0 {
		return m.key(r[m.pk])
	}
	b := make([]byte, 0, 32)
	for _, at := range m.pks {
		b = appendPart(b, r[at])
	}
	return b
}

// keyFrom encodes a primary key from the values of its fields, or the start of one if some
// of the last are left out.
func (m *meta) keyFrom(vs []aql.Value) []byte {
	if m.pk >= 0 {
		return m.key(vs[0])
	}
	b := make([]byte, 0, 32)
	for _, v := range vs {
		b = appendPart(b, v)
	}
	return b
}

// appendPart adds one field to a primary key of several. No value's encoding starts with
// that of another, so byte order is the order of the fields.
func appendPart(b []byte, v aql.Value) []byte {
	if n, ok := v.V.(int64); ok {
		return appendShort(b, n)
	}
	return append(append(b, v.V.(string)...), 0) // text never contains 0
}

// appendShort writes an integer in one to nine bytes, keeping order. The first byte is
// at least 8, and says how many follow:
//
//	0x80 to 0xef  the number itself, from 0 to 111
//	0xf0 to 0xf7  one to eight bytes follow, holding a larger number
//
// Negative numbers are the complement of all this for -1-n.
func appendShort(b []byte, n int64) []byte {
	u, flip := uint64(n), byte(0)
	if n < 0 {
		u, flip = ^u, 0xff
	}
	if u <= 0xef-0x80 {
		return append(b, (0x80+byte(u))^flip)
	}
	size := (bits.Len64(u) + 7) / 8
	b = append(b, (0xef+byte(size))^flip)
	for i := size - 1; i >= 0; i-- {
		b = append(b, byte(u>>(8*i))^flip)
	}
	return b
}

// shortSize is how long an integer written by appendShort is, from its first byte.
func shortSize(first byte) int {
	if first < 0x80 {
		first = ^first
	}
	return 1 + max(0, int(first)-0xef)
}

// maxIndexed is how much of a text value an index holds, in bytes. Readers check
// the record itself, so a cut value costs time but never a wrong answer.
const maxIndexed = 128

// appendIndexed adds a value to an index key. Order is kept, except that long
// texts with the same beginning are equal. Missing values come first.
func appendIndexed(b []byte, v aql.Value) []byte {
	switch x := v.V.(type) {
	case nil:
		return append(b, 0)
	case int64:
		return appendIndexedInt(b, x)
	case aql.Decimal: // of a field, so all have the same places
		return appendIndexedInt(b, x.Units)
	case float64:
		if x == 0 {
			x = 0 // negative zero equals zero
		}
		n := math.Float64bits(x)
		if n>>63 == 1 {
			n = ^n
		} else {
			n |= 1 << 63
		}
		return binary.BigEndian.AppendUint64(append(b, 1), n)
	case bool:
		if x {
			return append(b, 1, 1)
		}
		return append(b, 1, 0)
	default:
		s := v.V.(string)
		if len(s) > maxIndexed {
			s = s[:maxIndexed]
		}
		return append(append(append(b, 1), s...), 0) // text never contains 0
	}
}

func appendIndexedInt(b []byte, n int64) []byte {
	return binary.BigEndian.AppendUint64(append(b, 1), uint64(n)^1<<63)
}

// appendField is appendIndexed in the form the collection's own indexes have.
func (s *Schema) appendField(b []byte, v aql.Value) []byte {
	if s.Format >= 1 {
		switch x := v.V.(type) {
		case int64:
			return appendShort(b, x)
		case aql.Decimal:
			return appendShort(b, x.Units)
		}
	}
	return appendIndexed(b, v)
}

// entry starts an index key with the fields at the given positions.
func (s *Schema) entry(columns []int, r Row) []byte {
	b := make([]byte, 0, 48)
	for _, f := range columns {
		b = s.appendField(b, r[f])
	}
	return b
}

// primaryIn returns the primary key that ends an index entry on these fields, or nil if
// the entry is malformed.
func (m *meta) primaryIn(columns []int, entry []byte) []byte {
	for _, f := range columns {
		if len(entry) == 0 {
			return nil
		}
		size := 1
		if entry[0] != 0 {
			switch m.Fields[f].Type {
			case "INT", "DECIMAL":
				if size = 9; m.Format >= 1 {
					size = shortSize(entry[0])
				}
			case "FLOAT":
				size = 9
			case "BOOL":
				size = 2
			default:
				size = bytes.IndexByte(entry, 0) + 1
			}
		}
		if size == 0 || size >= len(entry) {
			return nil
		}
		entry = entry[size:]
	}
	return entry
}

// span is a range of keys, from start up to but not including end.
type span struct{ start, end []byte }

func startingWith(p []byte) span {
	end := bytes.Clone(p)
	for i := len(end) - 1; i >= 0; i-- {
		if end[i] < 0xff {
			end[i]++
			return span{p, end[:i+1]}
		}
	}
	return span{p, nil}
}
