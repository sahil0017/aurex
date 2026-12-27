package btree

import (
	"bytes"

	"github.com/sahil0017/aurex/core/page"
)

// Around returns the last entry whose key is <= key, and the first key after key. at
// and next are nil if there is none. They may be part of a page, so they must not be
// modified, and are valid only until the tree is next changed.
func (t *Tree) Around(key []byte) (at, val, next []byte, err error) {
	id := t.root
	for {
		p, err := t.node(id)
		if err != nil {
			return nil, nil, nil, err
		}
		if p.Type() == page.Internal {
			id = child(p, findChild(p, key))
			continue
		}
		i, found := findLeaf(p, key)
		if found {
			i++
		}
		if i > 0 {
			at = leafKey(p.Cell(i - 1))
			if val, err = t.look(p.Cell(i - 1)); err != nil {
				return nil, nil, nil, err
			}
		} else if at, val, err = t.before(t.root, key); err != nil {
			return nil, nil, nil, err
		}
		for i >= p.Count() {
			if p.Link() == 0 {
				return at, val, nil, nil
			}
			if p, err = t.node(p.Link()); err != nil {
				return nil, nil, nil, err
			}
			i = 0
		}
		return at, val, leafKey(p.Cell(i)), nil
	}
}

// before returns the last entry below a node whose key is < key.
func (t *Tree) before(id page.ID, key []byte) (at, val []byte, err error) {
	p, err := t.node(id)
	if err != nil {
		return nil, nil, err
	}
	if p.Type() == page.Leaf {
		i, _ := findLeaf(p, key)
		if i == 0 {
			return nil, nil, nil
		}
		val, err := t.look(p.Cell(i - 1))
		return bytes.Clone(leafKey(p.Cell(i - 1))), val, err
	}
	for c := findChild(p, key); c >= 0; c-- {
		if at, val, err = t.before(child(p, c), key); at != nil || err != nil {
			return at, val, err
		}
	}
	return nil, nil, nil
}
