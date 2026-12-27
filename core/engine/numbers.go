package engine

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/sahil0017/aurex/core/index/btree"
)

// A list is a sorted set of numbers, for indexes in which one key has many entries,
// such as the claims that contain a word. It is stored in blocks: the key is the
// list's name and the block's first number, and the value holds the distance from
// each number to the next, mostly one byte each. Blocks of a list never overlap.
//
// Numbers wait like the entries of PutLater, so a transaction changes each list once,
// however many numbers it adds.

// blockSize is about how many bytes of distances a block holds. Adding one number
// rewrites a block, so it should not be large.
const blockSize = 256

// appendNumber writes a number so that the bytes sort as the numbers do. The first
// byte is from 1 to 8.
func appendNumber(b []byte, n uint64) []byte {
	var x [9]byte
	binary.BigEndian.PutUint64(x[1:], n)
	i := 1
	for i < 8 && x[i] == 0 {
		i++
	}
	x[i-1] = byte(9 - i)
	return append(b, x[i-1:]...)
}

func parseNumber(b []byte) (uint64, bool) {
	if len(b) < 2 || len(b) > 9 || int(b[0]) != len(b)-1 {
		return 0, false
	}
	var n uint64
	for _, c := range b[1:] {
		n = n<<8 | uint64(c)
	}
	return n, true
}

// IsBlock reports whether an entry is a block, given its key after the list's name.
func IsBlock(rest []byte) bool { return len(rest) > 0 && rest[0] <= 8 }

// AppendBlock adds the numbers of a block, given its key after the list's name.
func AppendBlock(out []uint64, rest, val []byte) ([]uint64, error) {
	n, ok := parseNumber(rest)
	if !ok {
		return out, fmt.Errorf("%w: key of a list block", ErrCorrupt)
	}
	out = append(out, n)
	for len(val) > 0 {
		d, w := binary.Uvarint(val)
		if w <= 0 || d == 0 || d > math.MaxUint64-n {
			return out, fmt.Errorf("%w: list block", ErrCorrupt)
		}
		n += d
		out = append(out, n)
		val = val[w:]
	}
	return out, nil
}

// AddLater adds a number to a list. No list's name may be the start of another's, and
// any other keys that start with the name must continue with a byte above 8.
func (c *Collection) AddLater(list []byte, n uint64) error {
	l, err := c.waiting(list, nil, 9)
	if err != nil {
		return err
	}
	if l.lists == nil {
		l.lists = map[string]*[]uint64{}
	}
	ns := l.lists[string(list)]
	if ns == nil {
		ns = new([]uint64)
		l.lists[string(list)] = ns
	}
	*ns = append(*ns, n)
	l.numbers++
	return l.limit()
}

func (l *later) writeLists(t *btree.Tree) error {
	var old []uint64
	var key, val, was []byte
	for _, name := range slices.Sorted(maps.Keys(l.lists)) {
		add := *l.lists[name]
		slices.Sort(add)
		add = slices.Compact(add)
		block := func(k []byte) ([]byte, bool) {
			rest, ok := bytes.CutPrefix(k, []byte(name))
			return rest, ok && IsBlock(rest)
		}
		for len(add) > 0 {
			key = appendNumber(append(key[:0], name...), add[0])
			at, v, next, err := t.Around(key)
			if err != nil {
				return err
			}
			// These belong in the block found, before the next one.
			these := add
			if rest, ok := block(next); ok {
				limit, ok := parseNumber(rest)
				if !ok {
					return fmt.Errorf("%w: key of a list block", ErrCorrupt)
				}
				n, _ := slices.BinarySearch(add, limit)
				these = add[:n]
			}
			add = add[len(these):]
			old, was = old[:0], was[:0]
			rest, exists := block(at)
			if exists {
				if old, err = AppendBlock(old, rest, v); err != nil {
					return err
				}
				was = append(was, v...)
			}
			all := these
			if len(old) > 0 && old[len(old)-1] < these[0] {
				all = append(old, these...)
				old = all
			} else if len(old) > 0 {
				all = slices.Concat(old, these)
				slices.Sort(all)
				all = slices.Compact(all)
			}
			for first := true; len(all) > 0; first = false {
				key = appendNumber(append(key[:0], name...), all[0])
				val = val[:0]
				n := 1
				for ; n < len(all) && len(val) < blockSize; n++ {
					val = binary.AppendUvarint(val, all[n]-all[n-1])
				}
				all = all[n:]
				if first && exists && bytes.Equal(val, was) {
					continue
				}
				if err := t.Put(key, val); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
