package btree

import (
	"bytes"

	"github.com/sahil0017/aurex/core/page"
)

// Cursor iterates in key order following the B+ tree's O(1) right-sibling leaf
// links. The tree may be modified during iteration: if the tree version changes,
// the cursor automatically re-seeks to the first key after the one it last returned.
type Cursor struct {
	t       *Tree
	leaf    page.Page
	slot    int
	version uint64
	key     []byte
	err     error
}

// Seek returns a cursor on the first key >= key. A nil key means the start.
func (t *Tree) Seek(key []byte) *Cursor {
	c := &Cursor{t: t}
	c.seek(key)
	return c
}

func (c *Cursor) seek(key []byte) {
	c.version = c.t.p.Version()
	c.leaf = nil
	c.slot = 0
	c.key = nil
	id := c.t.root
	for {
		p, err := c.t.node(id)
		if err != nil {
			c.err = err
			return
		}
		if p.Type() == page.Leaf {
			c.leaf = p
			c.slot, _ = findLeaf(p, key)
			c.advanceToValid()
			return
		}
		id = child(p, findChild(p, key))
	}
}

// advanceToValid moves across leaf sibling links until positioned on a live
// slot or the end of the tree.
func (c *Cursor) advanceToValid() {
	c.key = nil
	for c.err == nil && c.leaf != nil {
		if c.slot < c.leaf.Count() {
			c.key = bytes.Clone(leafKey(c.leaf.Cell(c.slot)))
			return
		}
		nextID := c.leaf.Link()
		if nextID == 0 {
			c.leaf = nil
			return
		}
		p, err := c.t.node(nextID)
		if err != nil {
			c.err = err
			return
		}
		c.leaf = p
		c.slot = 0
	}
}

// Valid reports whether the cursor is on a record. When it is not, check Err.
func (c *Cursor) Valid() bool { return c.err == nil && c.key != nil }

func (c *Cursor) Err() error { return c.err }

// Key returns the current key, which the caller may keep.
func (c *Cursor) Key() []byte { return c.key }

// Value returns a copy of the current value. It must be called before any
// modification made since the cursor last moved.
func (c *Cursor) Value() ([]byte, error) {
	return c.t.value(c.leaf.Cell(c.slot))
}

func (c *Cursor) Next() {
	if !c.Valid() {
		return
	}
	if c.version != c.t.p.Version() {
		last := c.key
		c.seek(last)
		if !c.Valid() || !bytes.Equal(c.key, last) {
			return
		}
	}
	c.slot++
	c.advanceToValid()
}

// ScanRange calls fn for records with start <= key < end in key order, without
// copying: keys and values may be part of a page, so they must not be modified, and
// are valid only until the tree is next changed. fn must not change the tree.
func (t *Tree) ScanRange(start, end []byte, fn func(key, val []byte) error) error {
	id := t.root
	var p page.Page
	var err error
	for {
		if p, err = t.node(id); err != nil {
			return err
		}
		if p.Type() == page.Leaf {
			break
		}
		id = child(p, findChild(p, start))
	}
	slot, _ := findLeaf(p, start)
	for {
		n, last := p.Count(), false
		if end != nil && slot < n {
			// Many ranges are short, so look nearby for the end first.
			if near := min(slot+12, n-1); bytes.Compare(leafKey(p.Cell(near)), end) >= 0 {
				for n = slot; n < near && bytes.Compare(leafKey(p.Cell(n)), end) < 0; {
					n++
				}
				last = true
			} else if bytes.Compare(leafKey(p.Cell(n-1)), end) >= 0 {
				n, _ = findLeaf(p, end)
				last = true
			}
		}
		for ; slot < n; slot++ {
			cell := p.Cell(slot)
			v, err := t.look(cell)
			if err != nil {
				return err
			}
			if err := fn(leafKey(cell), v); err != nil {
				return err
			}
		}
		next := p.Link()
		if last || next == 0 {
			return nil
		}
		if p, err = t.node(next); err != nil {
			return err
		}
		slot = 0
	}
}
