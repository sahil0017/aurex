package kv

import (
	"fmt"
	"sync/atomic"

	"github.com/sahil0017/aurex/core/engine"
)

// Counter is the last number given to anything in a database, by any transaction. Two at
// once never get the same, though only one of them orders its changes by them.
type Counter struct{ last atomic.Uint64 }

// Numbers are those one transaction takes from a Counter.
type Numbers struct {
	from  *Counter
	took  uint64 // how many
	first uint64 // the counter before the first
	last  uint64

	// Names are the numbers that new claims and tasks were named after. When statements
	// are run again, Given holds the names from before, to be used again in order.
	Names, Given []uint64
}

// Start continues from the last change saved.
func (c *Counter) Start(tx *engine.Tx) error {
	s, _, err := Get[Stamp](tx, Meta, "stamp")
	c.last.Store(s.Seq)
	return err
}

// Serve makes a transaction take its numbers from the counter. Unless keep is set, they
// are given back if it is not committed and nobody has taken any since.
func (c *Counter) Serve(tx *engine.Tx, keep bool) *Numbers {
	n := &Numbers{from: c}
	tx.Numbers = n
	if !keep {
		tx.Ended = func(committed bool) {
			if !committed && n.took > 0 && n.last-n.first == n.took {
				c.last.CompareAndSwap(n.last, n.first)
			}
		}
	}
	return n
}

// after returns the next number, which is greater than seq.
func (n *Numbers) after(seq uint64) uint64 {
	for {
		was := n.from.last.Load()
		next := max(was, seq) + 1
		if n.from.last.CompareAndSwap(was, next) {
			if n.took++; n.took == 1 {
				n.first = was
			}
			n.last = next
			return next
		}
	}
}

// Name returns the number to name something new after. It is that of the change, which is
// unique, except when statements are run again: then it is what the first run gave, which
// someone may have seen.
func Name(tx *engine.Tx, s Stamp) (uint64, error) {
	n, ok := tx.Numbers.(*Numbers)
	if !ok {
		return s.Seq, nil
	}
	name := s.Seq
	if i := len(n.Names); i < len(n.Given) {
		if name = n.Given[i]; name > s.Seq {
			return 0, fmt.Errorf("%w: number %d was used before it was given", engine.ErrCorrupt, name)
		}
	}
	n.Names = append(n.Names, name)
	return name, nil
}
