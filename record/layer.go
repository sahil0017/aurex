package record

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// Main is the branch that all others come from.
const Main = "main"

// A branch sees records as they were when it forked, with its own changes. It keeps only
// what differs from its parent as it is now, in a collection over each of the parent's:
//
//	key -> 1 | value    or    key -> 0, if there is no such key on the branch
//
// Changing something on the parent first keeps the old value for every open branch that
// has none of its own. Indexes are kept in the same way, so everything that reads
// records works on a branch as it does on main.
//
// For the records a branch itself changes, another collection holds in the same form what
// was there before, which is what merging compares with.
const (
	ownPrefix  = "brn/" // branch, NUL, collection
	basePrefix = "chg/"
)

func ownName(branch, name string) string  { return ownPrefix + branch + "\x00" + name }
func baseName(branch, name string) string { return basePrefix + branch + "\x00" + name }

// layer is a collection as one branch sees it.
type layer struct {
	tx     *engine.Tx
	name   string // on main
	branch string
	c      *engine.Collection // for main
	under  *layer             // for other branches: the parent's
	own    *engine.Collection // and what differs, or nil if nothing does
	seen   int                // forks.made when own was last looked for
	forks  *forks             // nil for main until it is written to
	raw    bool               // written without regard to branches, as when an index is made
}

// forks is what a transaction knows of branches.
type forks struct {
	kids map[string][]string // the open branches from each, once needed
	made int                 // how many collections for branches were created
}

const forksKey = "record forks"

func forksOf(tx *engine.Tx) *forks {
	if f, ok := tx.Memo[forksKey].(*forks); ok {
		return f
	}
	f := &forks{kids: map[string][]string{}}
	if tx.Memo == nil {
		tx.Memo = map[string]any{}
	}
	tx.Memo[forksKey] = f
	return f
}

func (f *forks) of(tx *engine.Tx, branch string) ([]string, error) {
	if kids, ok := f.kids[branch]; ok {
		return kids, nil
	}
	c, err := tx.Collection(kv.Forks)
	if err != nil {
		return nil, err
	}
	var kids []string
	s := startingWith([]byte(kv.Key(branch, "")))
	err = c.Each(s.start, s.end, func(k, _ []byte) error {
		kids = append(kids, string(k[len(s.start):]))
		return nil
	})
	if err == nil {
		f.kids[branch] = kids
	}
	return kids, err
}

// Fork notes that a branch was created, or that an open one exists.
func Fork(tx *engine.Tx, branch, parent string) error {
	c, err := tx.Collection(kv.Forks)
	if err != nil {
		return err
	}
	k := []byte(kv.Key(parent, branch))
	if _, err := c.Look(k); err == nil || !errors.Is(err, engine.ErrNotFound) {
		return err
	}
	clear(tx.Memo)
	return c.Put(k, nil)
}

// unfork stops keeping old records for a branch.
func unfork(tx *engine.Tx, branch, parent string) error {
	clear(tx.Memo)
	c, err := tx.Collection(kv.Forks)
	if err != nil {
		return err
	}
	if err := c.Delete([]byte(kv.Key(parent, branch))); err != nil && !errors.Is(err, engine.ErrNotFound) {
		return err
	}
	return nil
}

// Close removes everything kept for a branch that was merged or discarded.
func Close(tx *engine.Tx, branch, parent string) error {
	if err := unfork(tx, branch, parent); err != nil {
		return err
	}
	all, err := tx.Collections()
	if err != nil {
		return err
	}
	for _, n := range all {
		if strings.HasPrefix(n, ownName(branch, "")) || strings.HasPrefix(n, baseName(branch, "")) {
			if err := tx.DropCollection(n); err != nil {
				return err
			}
		}
	}
	return nil
}

// line is the part of a branch that matters here.
type line struct{ Name, Parent, State string }

func lineOf(tx *engine.Tx, branch string) (line, error) {
	if branch == Main {
		return line{Name: Main, State: "open"}, nil
	}
	l, ok, err := kv.Get[line](tx, kv.Branches, branch)
	if err == nil && !ok {
		err = fmt.Errorf("branch %s does not exist", aql.Name(branch))
	}
	return l, err
}

// Standing returns the branch, or if its records were given up when it was closed, the
// nearest it came from that is open.
func Standing(tx *engine.Tx, branch string) (string, error) {
	for {
		l, err := lineOf(tx, branch)
		if err != nil || l.State == "open" {
			return branch, err
		}
		branch = l.Parent
	}
}

// find returns nil if there is no such collection.
func findCollection(tx *engine.Tx, name string) (*engine.Collection, error) {
	c, err := tx.Collection(name)
	if errors.Is(err, engine.ErrNoCollection) {
		return nil, nil
	}
	return c, err
}

func newLayer(tx *engine.Tx, branch, name string) (*layer, error) {
	l := &layer{tx: tx, name: name, branch: branch, seen: -1}
	if branch == Main {
		var err error
		l.c, err = tx.Collection(name)
		return l, err
	}
	b, err := lineOf(tx, branch)
	if err != nil {
		return nil, err
	}
	if b.State != "open" {
		return nil, fmt.Errorf("branch %s is %s, and its records were not kept", aql.Name(branch), b.State)
	}
	l.forks = forksOf(tx)
	l.under, err = newLayer(tx, b.Parent, name)
	return l, err
}

// mine returns the branch's own collection, or nil.
func (l *layer) mine() (*engine.Collection, error) {
	if l.own == nil && l.seen != l.forks.made {
		var err error
		if l.own, err = findCollection(l.tx, ownName(l.branch, l.name)); err != nil {
			return nil, err
		}
		l.seen = l.forks.made
	}
	return l.own, nil
}

func (f *forks) create(tx *engine.Tx, name string) (*engine.Collection, error) {
	c, err := findCollection(tx, name)
	if err != nil || c != nil {
		return c, err
	}
	f.made++
	return tx.CreateCollection(name)
}

func wrap(v []byte, there bool) []byte {
	if !there {
		return []byte{0}
	}
	return append(append(make([]byte, 0, 1+len(v)), 1), v...)
}

func unwrap(b []byte) (v []byte, there bool, err error) {
	if len(b) == 0 || b[0] > 1 {
		return nil, false, fmt.Errorf("%w: malformed branch entry", engine.ErrCorrupt)
	}
	return b[1:], b[0] == 1, nil
}

// Look, Each and the rest are as for an engine.Collection.

func (l *layer) Look(k []byte) ([]byte, error) {
	if l.under == nil {
		return l.c.Look(k)
	}
	own, err := l.mine()
	if err != nil {
		return nil, err
	}
	if own != nil {
		b, err := own.Look(k)
		if err == nil {
			v, there, err := unwrap(b)
			if err == nil && !there {
				err = engine.ErrNotFound
			}
			return v, err
		}
		if !errors.Is(err, engine.ErrNotFound) {
			return nil, err
		}
	}
	return l.under.Look(k)
}

func (l *layer) Each(start, end []byte, fn func(k, v []byte) error) error {
	if l.under == nil {
		return l.c.Each(start, end, fn)
	}
	own, err := l.mine()
	if err != nil {
		return err
	}
	type entry struct{ k, b []byte }
	var mine []entry
	if own != nil {
		if err := own.Each(start, end, func(k, b []byte) error { mine = append(mine, entry{k, b}); return nil }); err != nil {
			return err
		}
	}
	if mine == nil {
		return l.under.Each(start, end, fn)
	}
	stopped := false
	next := func() error {
		e := mine[0]
		mine = mine[1:]
		v, there, err := unwrap(e.b)
		if err == nil && there {
			err = fn(e.k, v)
			stopped = errors.Is(err, engine.ErrStop)
		}
		return err
	}
	err = l.under.Each(start, end, func(k, v []byte) error {
		for len(mine) > 0 {
			c := bytes.Compare(mine[0].k, k)
			if c > 0 {
				break
			}
			if err := next(); err != nil {
				return err
			}
			if c == 0 {
				return nil
			}
		}
		err := fn(k, v)
		stopped = errors.Is(err, engine.ErrStop)
		return err
	})
	for err == nil && !stopped && len(mine) > 0 {
		err = next()
	}
	if stopped {
		return nil
	}
	return err
}

func (l *layer) Estimate(start, end []byte) (int, error) {
	if l.under == nil {
		return l.c.Estimate(start, end)
	}
	n, err := l.under.Estimate(start, end)
	if err != nil {
		return 0, err
	}
	own, err := l.mine()
	if err != nil || own == nil {
		return n, err
	}
	m, err := own.Estimate(start, end)
	return n + m, err // some are counted twice, or not there
}

// before readies a key for a change: branches from this one keep what is there now, and
// so does this one if it has not changed the key before.
func (l *layer) before(k []byte) error {
	if l.raw {
		return nil
	}
	if l.forks == nil {
		l.forks = forksOf(l.tx)
	}
	kids, err := l.forks.of(l.tx, l.branch)
	if err != nil || len(kids) == 0 && l.under == nil {
		return err
	}
	var names []string
	for _, kid := range kids {
		names = append(names, ownName(kid, l.name))
	}
	if l.under != nil && strings.HasPrefix(l.name, prefix) {
		names = append(names, baseName(l.branch, l.name))
	}
	var was []byte
	for _, n := range names {
		c, err := l.forks.create(l.tx, n)
		if err != nil {
			return err
		}
		if _, err := c.Look(k); err == nil {
			continue
		} else if !errors.Is(err, engine.ErrNotFound) {
			return err
		}
		if was == nil {
			v, err := l.Look(k)
			if err != nil && !errors.Is(err, engine.ErrNotFound) {
				return err
			}
			was = wrap(v, err == nil)
		}
		if err := c.Put(k, was); err != nil {
			return err
		}
	}
	return nil
}

func (l *layer) put(k, b []byte) error {
	own, err := l.forks.create(l.tx, ownName(l.branch, l.name))
	if err != nil {
		return err
	}
	l.own = own
	return own.Put(k, b)
}

// expect returns ErrExists or ErrNotFound if a branch does not see what a change needs.
func (l *layer) expect(k []byte, there bool) error {
	_, err := l.Look(k)
	if err == nil && !there {
		return engine.ErrExists
	}
	if !there && errors.Is(err, engine.ErrNotFound) {
		return nil
	}
	return err
}

func (l *layer) Insert(k, v []byte) error {
	if l.under != nil {
		if err := l.expect(k, false); err != nil {
			return err
		}
	}
	if err := l.before(k); err != nil {
		return err
	}
	if l.under == nil {
		return l.c.Insert(k, v)
	}
	return l.put(k, wrap(v, true))
}

func (l *layer) Update(k, v []byte) error {
	if l.under != nil {
		if err := l.expect(k, true); err != nil {
			return err
		}
	}
	if err := l.before(k); err != nil {
		return err
	}
	if l.under == nil {
		return l.c.Update(k, v)
	}
	return l.put(k, wrap(v, true))
}

func (l *layer) Delete(k []byte) error {
	if l.under != nil {
		if err := l.expect(k, true); err != nil {
			return err
		}
	}
	if err := l.before(k); err != nil {
		return err
	}
	if l.under == nil {
		return l.c.Delete(k)
	}
	return l.put(k, wrap(nil, false))
}

// PutLater is for index entries, whose keys and values are not read again soon.
func (l *layer) PutLater(k, v []byte) error {
	if err := l.before(k); err != nil {
		return err
	}
	if l.under == nil {
		return l.c.PutLater(k, v)
	}
	return l.put(k, wrap(v, true))
}

// settled makes sure that no open branch has its own version of anything in a collection,
// since changing how records are stored would leave that behind. A branch that has
// changed no records, nor any from it, moves up to its parent's records as they are now.
// All of them, so that they still fit together.
func settled(tx *engine.Tx, name string) error {
	all, err := tx.Collections()
	if err != nil {
		return err
	}
	changed := map[string]bool{} // including by a branch from it
	for _, n := range all {
		rest, ok := strings.CutPrefix(n, basePrefix)
		if !ok {
			continue
		}
		for branch, _, _ := strings.Cut(rest, "\x00"); branch != Main && !changed[branch]; {
			changed[branch] = true
			l, err := lineOf(tx, branch)
			if err != nil {
				return err
			}
			branch = l.Parent
		}
	}
	moved := false
	for _, n := range all {
		rest, ok := strings.CutPrefix(n, ownPrefix)
		if !ok {
			continue
		}
		branch, of, _ := strings.Cut(rest, "\x00")
		if of != prefix+name {
			continue
		}
		if changed[branch] {
			return fmt.Errorf("branch %s has its own version of records in %s, so its definition cannot change until that branch is merged or discarded", aql.Name(branch), aql.Name(name))
		}
		for _, m := range all {
			if strings.HasPrefix(m, ownName(branch, "")) {
				if err := tx.DropCollection(m); err != nil {
					return err
				}
				moved = true
			}
		}
	}
	if moved {
		clear(tx.Memo)
	}
	return nil
}
