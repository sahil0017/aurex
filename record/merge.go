package record

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// Change is what a branch did to a record, compared with its parent as it is now.
type Change struct {
	Ref      aql.RecordRef
	What     string // "added", "changed" or "removed"
	Text     string // the fields
	Conflict string // why it cannot simply be merged, or empty
}

// change is one record to merge. Rows are nil where there is no record.
type change struct {
	t                  *table // on the parent
	base, mine, theirs Row
	fields             []int // changed differently on both sides
	whole              bool  // removed on one side and changed on the other, or added on both
}

// changes lists what a branch changed that its parent does not have yet.
func changes(tx *engine.Tx, branch, parent string) ([]change, error) {
	all, err := tx.Collections()
	if err != nil {
		return nil, err
	}
	var out []change
	for _, n := range all {
		name, ok := strings.CutPrefix(n, baseName(branch, prefix))
		if !ok {
			continue
		}
		from, err := open(tx, branch, name)
		if err != nil {
			return nil, err
		}
		to, err := open(tx, parent, name)
		if err != nil {
			return nil, err
		}
		c, err := tx.Collection(n)
		if err != nil {
			return nil, err
		}
		get := func(t *table, k []byte) (Row, error) {
			b, err := t.c.Look(k)
			if errors.Is(err, engine.ErrNotFound) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			return t.decode(b)
		}
		err = c.Each(nil, nil, func(k, b []byte) error {
			x := change{t: to}
			v, there, err := unwrap(b)
			if err == nil && there {
				x.base, err = to.decode(v)
			}
			if err == nil {
				x.mine, err = get(from, k)
			}
			if err == nil {
				x.theirs, err = get(to, k)
			}
			if err != nil {
				return err
			}
			if to.same(x.mine, x.base) || to.same(x.mine, x.theirs) {
				return nil
			}
			if !to.same(x.theirs, x.base) {
				if x.base == nil || x.mine == nil || x.theirs == nil {
					x.whole = true
				} else {
					for i := range x.mine {
						if !same(x.mine[i], x.base[i]) && !same(x.theirs[i], x.base[i]) && !same(x.mine[i], x.theirs[i]) {
							x.fields = append(x.fields, i)
						}
					}
				}
			}
			out = append(out, x)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func same(a, b aql.Value) bool {
	return a.V == nil && b.V == nil || a.V != nil && b.V != nil && a.V == b.V
}

func (t *table) same(a, b Row) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return bytes.Equal(t.encode(a), t.encode(b))
}

func (x *change) ref() aql.RecordRef {
	for _, r := range []Row{x.mine, x.theirs, x.base} {
		if r != nil {
			return x.t.ref(r)
		}
	}
	return aql.RecordRef{}
}

func (x *change) conflicts() bool { return x.whole || len(x.fields) > 0 }

// result is the record after merging, given which side wins where both changed it.
func (x *change) result(preferBranch bool) Row {
	if x.whole {
		if preferBranch {
			return x.mine
		}
		return x.theirs
	}
	if x.mine == nil || x.theirs == nil || x.base == nil {
		return x.mine
	}
	out := slices.Clone(x.theirs)
	for i := range out {
		if !same(x.mine[i], x.base[i]) && (preferBranch || !slices.Contains(x.fields, i)) {
			out[i] = x.mine[i]
		}
	}
	return out
}

func (x *change) describe(branch, parent string) Change {
	out := Change{Ref: x.ref(), What: "changed"}
	var parts []string
	switch {
	case x.mine == nil:
		out.What = "removed"
	case x.base == nil:
		out.What = "added"
		for i, v := range x.mine {
			if v.V != nil {
				parts = append(parts, aql.Name(x.t.Fields[i].Name)+": "+v.String())
			}
		}
	default:
		for i, v := range x.mine {
			if !same(v, x.base[i]) {
				parts = append(parts, fmt.Sprintf("%s: %s -> %s", aql.Name(x.t.Fields[i].Name), x.base[i], v))
			}
		}
	}
	out.Text = strings.Join(parts, ", ")
	b, p := aql.Name(branch), aql.Name(parent)
	switch {
	case x.whole && x.base == nil:
		out.Conflict = fmt.Sprintf("%s was added differently on %s and on %s", out.Ref, b, p)
	case x.whole && x.mine == nil:
		out.Conflict = fmt.Sprintf("%s was removed on %s and changed on %s", out.Ref, b, p)
	case x.whole:
		out.Conflict = fmt.Sprintf("%s was changed on %s and removed on %s", out.Ref, b, p)
	case len(x.fields) > 0:
		var fs []string
		for _, i := range x.fields {
			fs = append(fs, fmt.Sprintf("%s is %s on %s and %s on %s", aql.Name(x.t.Fields[i].Name), x.mine[i], b, x.theirs[i], p))
		}
		out.Conflict = fmt.Sprintf("%s was changed on both sides: %s", out.Ref, strings.Join(fs, "; "))
	}
	return out
}

// Changes describes what merging a branch would bring to its parent.
func Changes(tx *engine.Tx, branch, parent string) ([]Change, error) {
	xs, err := changes(tx, branch, parent)
	var out []Change
	for i := range xs {
		out = append(out, xs[i].describe(branch, parent))
	}
	return out, err
}

// Merge brings a branch's changes to its parent, and returns the records it wrote and
// how many changes it dropped or cut for the parent's. Where both changed the same
// field, or one removed what the other changed, preferBranch says which wins. The branch
// can only be closed afterwards.
func Merge(tx *engine.Tx, branch, parent string, preferBranch bool) (refs []aql.RecordRef, dropped int, err error) {
	xs, err := changes(tx, branch, parent)
	if err != nil {
		return nil, 0, err
	}
	// What the branch sees no longer matters.
	if err := unfork(tx, branch, parent); err != nil {
		return nil, 0, err
	}
	stop := func(err error) error { return fmt.Errorf("merge stopped, and nothing was changed: %w", err) }
	written := map[string][]Row{}
	var names []string
	var removed []change
	for i := range xs {
		x := &xs[i]
		if x.t, err = open(tx, parent, x.t.Name); err != nil {
			return nil, 0, err
		}
		now := x.result(preferBranch)
		if x.conflicts() && !preferBranch {
			dropped++
		}
		if x.t.same(now, x.theirs) {
			continue
		}
		if now != nil && x.t.rules != nil {
			if err := x.t.rules.check(x.t.meta, now); err != nil {
				return nil, 0, stop(err)
			}
		}
		if err := x.t.store(x.theirs, now); err != nil {
			return nil, 0, stop(err)
		}
		refs = append(refs, x.ref())
		if now == nil {
			removed = append(removed, *x)
			continue
		}
		if written[x.t.Name] == nil {
			names = append(names, x.t.Name)
		}
		written[x.t.Name] = append(written[x.t.Name], now)
	}
	// Each side was sound by itself, but both together need not be.
	for _, n := range names {
		t, err := open(tx, parent, n)
		if err == nil {
			err = t.validate(written[n])
		}
		if err != nil {
			return nil, 0, stop(err)
		}
	}
	by := map[string][]referrer{}
	for _, x := range removed {
		rs, ok := by[x.t.Name]
		if !ok {
			if rs, err = referrers(x.t); err != nil {
				return nil, 0, err
			}
			by[x.t.Name] = rs
		}
		for _, r := range rs {
			left, err := r.referring(x.ref().Key)
			if err != nil {
				return nil, 0, err
			}
			if len(left) > 0 {
				return nil, 0, stop(fmt.Errorf("%s was removed on %s, but %s on %s refers to it", x.ref(), aql.Name(branch), r.t.ref(left[0]), aql.Name(parent)))
			}
		}
	}
	return refs, dropped, nil
}
