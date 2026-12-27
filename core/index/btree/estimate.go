package btree

import (
	"bytes"

	"github.com/sahil0017/aurex/core/page"
)

// Estimate returns about how many keys k satisfy start <= k < end. A nil bound is
// open. It reads the pages at both ends and a few between, and supposes that the rest
// are as full as those. The result is exact if the keys are in two adjacent leaves.
func (t *Tree) Estimate(start, end []byte) (int, error) {
	if start != nil && end != nil && bytes.Compare(start, end) >= 0 {
		return 0, nil
	}
	return t.between(t.root, start, end)
}

func (t *Tree) between(id page.ID, start, end []byte) (int, error) {
	p, err := t.node(id)
	if err != nil {
		return 0, err
	}
	first, last := 0, p.Count()
	if p.Type() == page.Leaf {
		if start != nil {
			first, _ = findLeaf(p, start)
		}
		if end != nil {
			last, _ = findLeaf(p, end)
		}
		return last - first, nil
	}
	if start != nil {
		first = findChild(p, start)
	}
	if end != nil {
		last = findChild(p, end)
	}
	if first == last {
		return t.between(child(p, first), start, end)
	}
	n, err := t.between(child(p, first), start, nil)
	if err != nil {
		return 0, err
	}
	m, err := t.between(child(p, last), nil, end)
	if err != nil {
		return 0, err
	}
	middle, err := t.sample(p, first+1, last)
	return n + m + middle, err
}

// sample estimates how many keys are under the children from first up to last.
func (t *Tree) sample(p page.Page, first, last int) (int, error) {
	n := last - first
	if n == 0 {
		return 0, nil
	}
	c, err := t.node(child(p, first))
	if err != nil {
		return 0, err
	}
	take := min(n, 3)
	if c.Type() == page.Leaf {
		take = min(n, 8)
	}
	total := 0
	for i := range take {
		c, err := t.node(child(p, first+(2*i+1)*n/(2*take)))
		if err != nil {
			return 0, err
		}
		k := c.Count()
		if c.Type() == page.Internal {
			if k, err = t.sample(c, 0, k+1); err != nil {
				return 0, err
			}
		}
		total += k
	}
	return total * n / take, nil
}
