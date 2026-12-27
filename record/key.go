package record

import (
	"bytes"
	"encoding/binary"
	"math"

	"github.com/sahil0017/aurex/query/aql"
)

// key encodes a primary key so that byte order is value order.
func key(v aql.Value) []byte {
	if n, ok := v.V.(int64); ok {
		return binary.BigEndian.AppendUint64(append(make([]byte, 0, 10), 'i'), uint64(n)^1<<63)
	}
	s := v.V.(string)
	return append(append(make([]byte, 0, 1+len(s)), 's'), s...)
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

// entry starts an index key with the fields at the given positions.
func entry(columns []int, r Row) []byte {
	b := make([]byte, 0, 48)
	for _, f := range columns {
		b = appendIndexed(b, r[f])
	}
	return b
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
