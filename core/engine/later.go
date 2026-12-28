package engine

import (
	"bytes"
	"fmt"
	"slices"

	"github.com/sahil0017/aurex/core/index/btree"
)

// Writes to an index arrive in no useful order, and each one alone has to find its
// page. So PutLater collects them, and they are written in key order, page by page,
// when the transaction commits or first uses the collection again. Until then they
// are part of the transaction like any other change.
type later struct {
	c    *Collection
	data []byte // keys and values, one after another
	at   []pending

	lists map[string]int // position in names
	names []string
	adds  []addition
}

// addition is a number to add to a list.
type addition struct {
	list int
	n    uint64
}

type pending struct {
	lead          uint64 // from the start of the key, to sort by
	key, val, end int    // offsets into data
}

// most limits how many entries wait, and so their memory.
const most = 1 << 16

// PutLater is Put for entries that the transaction is unlikely to read back.
func (c *Collection) PutLater(key, val []byte) error {
	l, err := c.waiting(key, val, 0)
	if err != nil {
		return err
	}
	p := pending{lead: btree.Lead(key), key: len(l.data)}
	l.data = append(l.data, key...)
	p.val = len(l.data)
	l.data = append(l.data, val...)
	p.end = len(l.data)
	l.at = append(l.at, p)
	return l.limit()
}

// waiting returns the writes that wait for a collection, once it is sure that a key,
// which may grow by some bytes, and value can be stored.
func (c *Collection) waiting(key, val []byte, grow int) (*later, error) {
	if err := c.tx.check(true); err != nil {
		return nil, err
	}
	size := c.tx.db.file.PageSize()
	if err := btree.Validate(size, key, val); err != nil {
		return nil, err
	}
	if n := len(key) + grow; n > btree.MaxKey(size) {
		return nil, fmt.Errorf("%w: %d bytes, limit %d", btree.ErrKeySize, n, btree.MaxKey(size))
	}
	l := c.tx.later[c.name]
	if l == nil {
		if _, err := c.tree(); err != nil { // so that a missing collection is an error now
			return nil, err
		}
		l = &later{c: c}
		if c.tx.later == nil {
			c.tx.later = map[string]*later{}
		}
		c.tx.later[c.name] = l
	}
	return l, nil
}

// limit writes what waits if it has become too much.
func (l *later) limit() error {
	if len(l.at)+len(l.adds) < most {
		return nil
	}
	_, err := l.c.tree()
	return err
}

func (l *later) write(t *btree.Tree) error {
	key := func(p pending) []byte { return l.data[p.key:p.val] }
	slices.SortFunc(l.at, func(a, b pending) int {
		if a.lead != b.lead {
			if a.lead < b.lead {
				return -1
			}
			return 1
		}
		if n := bytes.Compare(key(a), key(b)); n != 0 {
			return n
		}
		return a.key - b.key
	})
	// Of several writes to a key only the last counts.
	keep := l.at[:0]
	for i, p := range l.at {
		if i+1 == len(l.at) || p.lead != l.at[i+1].lead || !bytes.Equal(key(p), key(l.at[i+1])) {
			keep = append(keep, p)
		}
	}
	err := t.PutSorted(len(keep), func(i int) (k, v []byte) {
		p := keep[i]
		return key(p), l.data[p.val:p.end]
	})
	if err != nil {
		return err
	}
	return l.writeLists(t)
}

// Grown returns by how many bytes the transaction has made the database's contents
// larger so far, in whole pages, or smaller if negative.
func (tx *Tx) Grown() (int64, error) {
	if err := tx.check(true); err != nil {
		return 0, err
	}
	err := tx.settle()
	return int64(tx.grown) * int64(tx.db.file.PageSize()), err
}

// settle writes everything that is waiting.
func (tx *Tx) settle() error {
	for len(tx.later) > 0 {
		for _, l := range tx.later {
			if _, err := l.c.tree(); err != nil {
				return err
			}
			break // tree has removed it
		}
	}
	return nil
}
