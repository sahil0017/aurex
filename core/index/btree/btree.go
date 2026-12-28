// Package btree implements a B+ tree over variable-length keys and values.
//
// Records live in the leaves. An internal node with n cells has n+1 children:
// its link is child 0, and cell i holds (child i+1, the smallest key that child
// may contain). The root page never moves, so a tree is identified by its root.
//
//	leaf cell:     u8 flags | u16 key length | key | value
//	  overflowing: u8 flags | u16 key length | key | u32 value length | u64 first page
//	internal cell: u64 child | key
package btree

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/sahil0017/aurex/core/page"
)

var (
	ErrKeySize   = errors.New("key is empty or too long")
	ErrValueSize = errors.New("value is too long")
)

// MaxValue is the largest value accepted.
const MaxValue = 64 << 20

const flagOverflow = 1

var le = binary.LittleEndian

// Pager supplies pages. Pages from Page are read-only; pages from Mut and Alloc
// belong to the current transaction and may be changed until the next Rest or they are freed.
type Pager interface {
	PageSize() int
	Page(page.ID) (page.Page, error)
	Mut(page.ID) (page.Page, error)
	Alloc(page.Type) (page.Page, error)
	Free(page.ID) error
	// Version changes whenever any page may have changed.
	Version() uint64
	// Rest is called when nothing holds a page from Mut or Alloc in order to change it, so
	// a later Mut may return a different copy. Those already returned must not change.
	Rest() error
}

type Tree struct {
	p    Pager
	root page.ID
}

func Open(p Pager, root page.ID) *Tree { return &Tree{p, root} }

// Make is Open for a tree kept inside something else.
func Make(p Pager, root page.ID) Tree { return Tree{p, root} }

// Create makes an empty tree.
func Create(p Pager) (*Tree, error) {
	r, err := p.Alloc(page.Leaf)
	if err != nil {
		return nil, err
	}
	return &Tree{p, r.ID()}, nil
}

func (t *Tree) Root() page.ID { return t.root }

// MaxKey is the longest key for a page size.
func MaxKey(pageSize int) int { return pageSize / 8 }

func (t *Tree) capacity() int { return t.p.PageSize() - page.HeaderSize }

// Four maximal cells always fit in a page, so splitting in two always succeeds.
func (t *Tree) maxCell() int { return t.capacity()/4 - page.SlotSize }

func leafKey(c []byte) []byte { return c[3:][:le.Uint16(c[1:])] }

func innerKey(c []byte) []byte    { return c[8:] }
func innerChild(c []byte) page.ID { return page.ID(le.Uint64(c)) }

func innerCell(child page.ID, key []byte) []byte {
	return append(le.AppendUint64(make([]byte, 0, 8+len(key)), uint64(child)), key...)
}

// child returns the ith of an internal node's Count()+1 children.
func child(p page.Page, i int) page.ID {
	if i == 0 {
		return p.Link()
	}
	return innerChild(p.Cell(i - 1))
}

// findLeaf returns the first slot whose key is >= key.
func findLeaf(p page.Page, key []byte) (int, bool) {
	i, equal := search(p, key, 3)
	return i, equal
}

// findChild returns the index of the child whose range includes key.
func findChild(p page.Page, key []byte) int {
	i, equal := search(p, key, 8)
	if equal {
		i++
	}
	return i
}

// search returns the first slot whose key, which starts at the given offset in its
// cell, is >= key. Most comparisons are settled by eight or sixteen bytes, which are
// compared as numbers.
func search(p page.Page, key []byte, at int) (int, bool) {
	first := Lead(key)
	var second uint64
	if len(key) > 8 {
		second = Lead(key[8:])
	}
	cell := func(i int) []byte {
		if at == 3 {
			return leafKey(p.Cell(i))
		}
		return innerKey(p.Cell(i))
	}
	lo, hi := 0, p.Count()
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		k := cell(m)
		got, want := Lead(k), first
		if got == want && len(k) > 8 && len(key) > 8 {
			got, want = Lead(k[8:]), second
		}
		if got == want {
			c := bytes.Compare(k, key)
			if c == 0 {
				return m, true
			}
			got, want = uint64(1+c), 1
		}
		if got < want {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return lo, false
}

// Lead returns the first eight bytes as a number, with zeros after a shorter key. If
// two keys give different numbers, those are in the same order as the keys.
func Lead(k []byte) uint64 {
	if len(k) >= 8 {
		return binary.BigEndian.Uint64(k)
	}
	var x uint64
	for _, c := range k {
		x = x<<8 | uint64(c)
	}
	return x << (8 * (8 - len(k)))
}

func (t *Tree) node(id page.ID) (page.Page, error) {
	p, err := t.p.Page(id)
	if err == nil && p.Type() != page.Leaf && p.Type() != page.Internal {
		err = fmt.Errorf("%w: page %d is not a tree node", page.ErrCorrupt, id)
	}
	return p, err
}

// Get returns a copy of the value stored under key.
func (t *Tree) Get(key []byte) ([]byte, bool, error) {
	return t.GetInto(key, nil)
}

// GetInto appends the value stored under key to dst[:0] when it fits inline,
// allowing callers to reuse buffers and avoid allocations on hot lookups.
func (t *Tree) GetInto(key, dst []byte) ([]byte, bool, error) {
	id := t.root
	for {
		p, err := t.node(id)
		if err != nil {
			return nil, false, err
		}
		if p.Type() == page.Internal {
			id = child(p, findChild(p, key))
			continue
		}
		i, ok := findLeaf(p, key)
		if !ok {
			return nil, false, nil
		}
		v, err := t.valueInto(p.Cell(i), dst)
		return v, err == nil, err
	}
}

// Look is Get without copying: the value may be part of a page, so it must not be
// modified, and is valid only until the tree is next changed.
func (t *Tree) Look(key []byte) ([]byte, bool, error) {
	id := t.root
	for {
		p, err := t.node(id)
		if err != nil {
			return nil, false, err
		}
		if p.Type() == page.Internal {
			id = child(p, findChild(p, key))
			continue
		}
		i, ok := findLeaf(p, key)
		if !ok {
			return nil, false, nil
		}
		v, err := t.look(p.Cell(i))
		return v, err == nil, err
	}
}

func (t *Tree) look(cell []byte) ([]byte, error) {
	if cell[0]&flagOverflow == 0 {
		return cell[3+int(le.Uint16(cell[1:])):], nil
	}
	return t.valueInto(cell, nil)
}

func (t *Tree) value(cell []byte) ([]byte, error) {
	return t.valueInto(cell, nil)
}

func (t *Tree) valueInto(cell, dst []byte) ([]byte, error) {
	rest := cell[3+len(leafKey(cell)):]
	if cell[0]&flagOverflow == 0 {
		if dst == nil {
			return append([]byte{}, rest...), nil
		}
		return append(dst[:0], rest...), nil
	}
	need := int(le.Uint32(rest))
	var out []byte
	if cap(dst) >= need {
		out = dst[:0]
	} else {
		out = make([]byte, 0, need)
	}
	err := t.overflow(cell, func(_ page.ID, b []byte) error {
		out = append(out, b...)
		return nil
	})
	return out, err
}

// overflow visits the pages holding a cell's value, if it has any.
func (t *Tree) overflow(cell []byte, fn func(page.ID, []byte) error) error {
	if cell[0]&flagOverflow == 0 {
		return nil
	}
	rest := cell[3+len(leafKey(cell)):]
	left, id := int(le.Uint32(rest)), page.ID(le.Uint64(rest[4:]))
	for left > 0 {
		p, err := t.p.Page(id)
		if err != nil {
			return err
		}
		if p.Type() != page.Overflow {
			return fmt.Errorf("%w: page %d is not an overflow page", page.ErrCorrupt, id)
		}
		n := min(left, t.capacity())
		next := p.Link() // read first: fn may free the page
		if err := fn(id, p.Body()[:n]); err != nil {
			return err
		}
		left -= n
		id = next
	}
	return nil
}

func (t *Tree) freeOverflow(cell []byte) error {
	return t.overflow(cell, func(id page.ID, _ []byte) error { return t.p.Free(id) })
}

// Validate reports whether Put would accept a key and value.
func (t *Tree) Validate(key, val []byte) error { return Validate(t.p.PageSize(), key, val) }

// Validate is Tree.Validate for any tree with this page size.
func Validate(pageSize int, key, val []byte) error {
	if m := MaxKey(pageSize); len(key) == 0 || len(key) > m {
		return fmt.Errorf("%w: %d bytes, limit %d", ErrKeySize, len(key), m)
	}
	if len(val) > MaxValue {
		return fmt.Errorf("%w: %d bytes, limit %d", ErrValueSize, len(val), MaxValue)
	}
	return nil
}

func (t *Tree) leafCell(key, val []byte) ([]byte, error) {
	c := make([]byte, 1, 3+len(key)+min(len(val), t.maxCell()))
	c = le.AppendUint16(c, uint16(len(key)))
	c = append(c, key...)
	if len(c)+len(val) <= t.maxCell() {
		return append(c, val...), nil
	}
	c[0] = flagOverflow
	c = le.AppendUint32(c, uint32(len(val)))
	first := page.ID(0)
	// Build the chain back to front so each page can link to the next.
	size := t.capacity()
	for at := (len(val) - 1) / size * size; at >= 0; at -= size {
		p, err := t.p.Alloc(page.Overflow)
		if err != nil {
			return nil, err
		}
		copy(p.Body(), val[at:])
		p.SetLink(first)
		first = p.ID()
	}
	return le.AppendUint64(c, uint64(first)), nil
}

// split describes a new right sibling to be linked into the parent.
type split struct {
	key   []byte
	right page.ID
}

// Put stores a value, replacing any existing one. Errors other than those from
// Validate leave the tree unusable, and the transaction must be abandoned.
func (t *Tree) Put(key, val []byte) error { return t.PutIf(key, val, nil) }

// PutIf is Put if allowed returns nil on being told whether the key exists. If it
// returns an error, that is returned and nothing has changed.
func (t *Tree) PutIf(key, val []byte, allowed func(exists bool) error) error {
	if err := t.Validate(key, val); err != nil {
		return err
	}
	if err := t.p.Rest(); err != nil {
		return err
	}
	if allowed != nil && 3+len(key)+len(val) > t.maxCell() {
		// Storing a long value takes pages, so ask before that.
		_, ok, err := t.Look(key)
		if err == nil {
			err = allowed(ok)
		}
		if err != nil {
			return &Refused{err}
		}
		allowed = nil
	}
	cell, err := t.leafCell(key, val)
	if err != nil {
		return err
	}
	s, err := t.insert(t.root, key, cell, allowed)
	if err != nil || s == nil {
		return err
	}
	// Move the root's content down one level so that its page id is stable.
	root, err := t.p.Mut(t.root)
	if err != nil {
		return err
	}
	left, err := t.p.Alloc(root.Type())
	if err != nil {
		return err
	}
	id := left.ID()
	copy(left, root)
	left.SetID(id)
	root.Reset(t.root, page.Internal)
	root.SetLink(id)
	root.Insert(0, innerCell(s.right, s.key))
	return nil
}

// PutSorted is Put for many entries in key order. Entries that belong on the same
// page go there together, without finding it again for each.
func (t *Tree) PutSorted(n int, entry func(i int) (key, val []byte)) error {
	var leaf page.Page // where the last entry went, if another may follow
	var end []byte     // keys from here on belong on later pages; nil for none
	var cell []byte
	for i := range n {
		key, val := entry(i)
		if err := t.Validate(key, val); err != nil {
			return err
		}
		if leaf == nil || end != nil && bytes.Compare(key, end) >= 0 {
			if err := t.p.Rest(); err != nil {
				return err
			}
			id := t.root
			for end = nil; ; {
				p, err := t.node(id)
				if err != nil {
					return err
				}
				if p.Type() == page.Leaf {
					break
				}
				c := findChild(p, key)
				if c < p.Count() {
					end = innerKey(p.Cell(c))
				}
				id = child(p, c)
			}
			var err error
			if leaf, err = t.p.Mut(id); err != nil {
				return err
			}
		}
		if 3+len(key)+len(val) <= t.maxCell() {
			at, found := leaf.Count(), false
			if at > 0 && bytes.Compare(leafKey(leaf.Cell(at-1)), key) >= 0 {
				at, found = findLeaf(leaf, key)
			}
			if !found {
				cell = le.AppendUint16(append(cell[:0], 0), uint16(len(key)))
				cell = append(append(cell, key...), val...)
				if leaf.Insert(at, cell) {
					leaf.SetLatest(at)
					continue
				}
			}
		}
		if err := t.Put(key, val); err != nil {
			return err
		}
		leaf = nil // it may have been split
	}
	return nil
}

// Refused reports an error from the caller's own check, which changed nothing.
type Refused struct{ Err error }

func (r *Refused) Error() string { return r.Err.Error() }
func (r *Refused) Unwrap() error { return r.Err }

func (t *Tree) insert(id page.ID, key, cell []byte, allowed func(exists bool) error) (*split, error) {
	p, err := t.node(id)
	if err != nil {
		return nil, err
	}
	var i int
	if p.Type() == page.Leaf {
		var found bool
		if n := p.Count(); n > 0 && bytes.Compare(leafKey(p.Cell(n-1)), key) < 0 {
			i = n // keys often arrive in order
		} else {
			i, found = findLeaf(p, key)
		}
		if allowed != nil {
			if err := allowed(found); err != nil {
				return nil, &Refused{err}
			}
		}
		if p, err = t.p.Mut(id); err != nil {
			return nil, err
		}
		if found {
			if err := t.freeOverflow(p.Cell(i)); err != nil {
				return nil, err
			}
			p.Remove(i)
		}
	} else {
		i = findChild(p, key)
		s, err := t.insert(child(p, i), key, cell, allowed)
		if err != nil || s == nil {
			return nil, err
		}
		if p, err = t.p.Mut(id); err != nil {
			return nil, err
		}
		cell = innerCell(s.right, s.key)
	}
	if p.Insert(i, cell) {
		if p.Type() == page.Leaf {
			p.SetLatest(i)
		}
		return nil, nil
	}
	return t.split(p, i, cell)
}

// split divides p, with cell added at slot i, between p and a new right sibling.
func (t *Tree) split(p page.Page, i int, cell []byte) (*split, error) {
	leaf := p.Type() == page.Leaf
	if leaf && i == p.Count() {
		// Appending: leave the left page full, as keys often arrive in order.
		right, err := t.p.Alloc(page.Leaf)
		if err != nil {
			return nil, err
		}
		right.SetLink(p.Link())
		p.SetLink(right.ID())
		if !right.Insert(0, cell) {
			return nil, errors.New("btree: split does not fit")
		}
		right.SetLatest(0)
		return &split{key: bytes.Clone(leafKey(cell)), right: right.ID()}, nil
	}
	old := p.Clone()
	cells := make([][]byte, 0, p.Count()+1)
	total := 0
	for j := range old.Count() {
		if j == i {
			cells = append(cells, cell)
		}
		cells = append(cells, old.Cell(j))
	}
	if i == old.Count() {
		cells = append(cells, cell)
	}
	for _, c := range cells {
		total += len(c) + page.SlotSize
	}
	// cut is the first cell that does not stay on the left.
	cut, size := 0, 0
	for size < total/2 {
		size += len(cells[cut]) + page.SlotSize
		cut++
	}
	if inOrder := leaf && i > 0 && p.Latest() == i-1; inOrder {
		// Keys are arriving in order here, so more will follow this one. Splitting next
		// to it lets them fill the page it is on, instead of leaving half of it empty.
		left := 0
		for _, c := range cells[:i] {
			left += len(c) + page.SlotSize
		}
		if cut = i; left < total/2 {
			cut = i + 1
		}
	}
	right, err := t.p.Alloc(p.Type())
	if err != nil {
		return nil, err
	}
	s := &split{right: right.ID()}
	from := cut
	if leaf {
		s.key = bytes.Clone(leafKey(cells[cut]))
	} else {
		cut = min(cut, len(cells)-2)
		s.key = bytes.Clone(innerKey(cells[cut])) // moves up rather than being copied
		right.SetLink(innerChild(cells[cut]))
		from = cut + 1
	}
	link := p.Link()
	p.Reset(p.ID(), p.Type())
	if leaf {
		// Maintain right-sibling leaf chain: p -> right -> old next leaf.
		p.SetLink(right.ID())
		right.SetLink(link)
	} else {
		p.SetLink(link)
	}
	if !fill(p, cells[:cut]) || !fill(right, cells[from:]) {
		return nil, errors.New("btree: split does not fit")
	}
	if leaf && i < cut {
		p.SetLatest(i)
	} else if leaf {
		right.SetLatest(i - cut)
	}
	return s, nil
}

func fill(p page.Page, cells [][]byte) bool {
	for _, c := range cells {
		if !p.Insert(p.Count(), c) {
			return false
		}
	}
	return true
}

// Delete removes key, reporting whether it was present.
func (t *Tree) Delete(key []byte) (bool, error) {
	if err := t.p.Rest(); err != nil {
		return false, err
	}
	found, err := t.remove(t.root, key)
	if err != nil || !found {
		return false, err
	}
	for { // drop levels that no longer branch
		p, err := t.node(t.root)
		if err != nil {
			return false, err
		}
		if p.Type() != page.Internal || p.Count() > 0 {
			return true, nil
		}
		only := p.Link()
		c, err := t.node(only)
		if err != nil {
			return false, err
		}
		if p, err = t.p.Mut(t.root); err != nil {
			return false, err
		}
		copy(p, c)
		p.SetID(t.root)
		if err := t.p.Free(only); err != nil {
			return false, err
		}
	}
}

func (t *Tree) remove(id page.ID, key []byte) (bool, error) {
	p, err := t.node(id)
	if err != nil {
		return false, err
	}
	if p.Type() == page.Leaf {
		i, found := findLeaf(p, key)
		if !found {
			return false, nil
		}
		if p, err = t.p.Mut(id); err != nil {
			return false, err
		}
		if err := t.freeOverflow(p.Cell(i)); err != nil {
			return false, err
		}
		p.Remove(i)
		return true, nil
	}
	i := findChild(p, key)
	found, err := t.remove(child(p, i), key)
	if err != nil || !found {
		return false, err
	}
	c, err := t.node(child(p, i))
	if err != nil {
		return false, err
	}
	if c.Used() >= t.capacity()/4 {
		return true, nil
	}
	merged := false
	if i < p.Count() {
		merged, err = t.merge(id, i)
	}
	if err == nil && !merged && i > 0 {
		_, err = t.merge(id, i-1)
	}
	return err == nil, err
}

// merge folds child i+1 of a node into child i if both fit in one page.
func (t *Tree) merge(id page.ID, i int) (bool, error) {
	p, err := t.node(id)
	if err != nil {
		return false, err
	}
	l, err := t.node(child(p, i))
	if err != nil {
		return false, err
	}
	r, err := t.node(child(p, i+1))
	if err != nil {
		return false, err
	}
	var cells [][]byte
	need := l.Used() + r.Used()
	if r.Type() == page.Internal {
		sep := innerCell(r.Link(), innerKey(p.Cell(i)))
		cells = append(cells, sep)
		need += len(sep) + page.SlotSize
	}
	if need > t.capacity() {
		return false, nil
	}
	for j := range r.Count() {
		cells = append(cells, r.Cell(j))
	}
	if l, err = t.p.Mut(l.ID()); err != nil {
		return false, err
	}
	if !fill(l, cells) {
		return false, errors.New("btree: merge does not fit")
	}
	if r.Type() == page.Leaf {
		// Preserve right-sibling leaf chain across the merged leaf.
		l.SetLink(r.Link())
	}
	if err := t.p.Free(r.ID()); err != nil {
		return false, err
	}
	if p, err = t.p.Mut(id); err != nil {
		return false, err
	}
	p.Remove(i)
	return true, nil
}

// Drop frees every page of the tree, including the root.
func (t *Tree) Drop() error { return t.drop(t.root) }

func (t *Tree) drop(id page.ID) error {
	if err := t.p.Rest(); err != nil {
		return err
	}
	p, err := t.node(id)
	if err != nil {
		return err
	}
	if p.Type() == page.Internal {
		for i := range p.Count() + 1 {
			if err := t.drop(child(p, i)); err != nil {
				return err
			}
		}
	} else {
		for i := range p.Count() {
			if err := t.freeOverflow(p.Cell(i)); err != nil {
				return err
			}
		}
	}
	return t.p.Free(id)
}

// Check verifies ordering, key ranges and uniform depth, calling visit once for
// every page the tree uses. It returns the number of records.
func (t *Tree) Check(visit func(page.ID) error) (int, error) {
	depth, records := -1, 0
	var leaves []page.ID
	var walk func(id page.ID, lo, hi []byte, d int) error
	walk = func(id page.ID, lo, hi []byte, d int) error {
		if err := visit(id); err != nil {
			return err
		}
		p, err := t.node(id)
		if err != nil {
			return err
		}
		bad := func(msg string) error {
			return fmt.Errorf("%w: tree page %d: %s", page.ErrCorrupt, id, msg)
		}
		leaf := p.Type() == page.Leaf
		if leaf {
			leaves = append(leaves, id)
			if depth < 0 {
				depth = d
			}
			if d != depth {
				return bad("leaves at different depths")
			}
		}
		var prev []byte
		for i := range p.Count() {
			k := innerKey
			if leaf {
				k = leafKey
			}
			key := k(p.Cell(i))
			if prev != nil && bytes.Compare(prev, key) >= 0 {
				return bad("keys out of order")
			}
			if lo != nil && bytes.Compare(key, lo) < 0 || hi != nil && bytes.Compare(key, hi) >= 0 {
				return bad("key outside the range given by its parent")
			}
			prev = key
			if leaf {
				records++
				if err := t.overflow(p.Cell(i), func(id page.ID, _ []byte) error { return visit(id) }); err != nil {
					return err
				}
			}
		}
		if leaf {
			return nil
		}
		for i := range p.Count() + 1 {
			clo, chi := lo, hi
			if i > 0 {
				clo = innerKey(p.Cell(i - 1))
			}
			if i < p.Count() {
				chi = innerKey(p.Cell(i))
			}
			if err := walk(child(p, i), clo, chi, d+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(t.root, nil, nil, 0); err != nil {
		return records, err
	}
	// Verify the right-sibling leaf chain matches left-to-right tree order.
	for i, id := range leaves {
		p, err := t.node(id)
		if err != nil {
			return records, err
		}
		var want page.ID
		if i+1 < len(leaves) {
			want = leaves[i+1]
		}
		if p.Link() != want {
			return records, fmt.Errorf("%w: leaf %d next link is %d, want %d", page.ErrCorrupt, id, p.Link(), want)
		}
	}
	return records, nil
}
