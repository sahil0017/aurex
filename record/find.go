package record

import (
	"errors"
	"slices"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

type find struct {
	q                aql.Find // with clean names
	sc               *scope
	t                *table // the first source
	fields           []string
	names            []string
	plan             *plan    // for one source
	join             *joining // for several
	groups           *groups  // if the results are totals
	unordered        bool     // the order of what is totalled does not matter
	sorted, returned int
	sort             time.Duration
	first            []Step // queries within this, which were run to plan it
	one              [1]Row // space for value
}

// leaves lists the fields that names mention, once each.
func leaves(names []string) (out []string) {
	for _, n := range names {
		for _, x := range aql.Leaves(n) {
			if !slices.Contains(out, x) {
				out = append(out, x)
			}
		}
	}
	return out
}

func newFind(tx *engine.Tx, branch string, q aql.Find) (*find, error) {
	s := &solver{tx: tx, branch: branch}
	if err := s.all(&q); err != nil {
		return nil, err
	}
	sc, err := newScope(tx, branch, &q)
	if err != nil {
		return nil, err
	}
	names, err := sc.tidy(&q)
	if err != nil {
		return nil, err
	}
	if q.Distinct {
		if grouped(q) {
			return nil, &ErrSimple{errors.New("DISTINCT cannot be used with GROUP BY, HAVING or totals")}
		}
		q.GroupBy = slices.Clone(q.Fields)
	}
	f := &find{q: q, sc: sc, t: sc.sources[0].t, fields: q.Fields, names: names, first: s.steps}
	needed := q.Fields[:len(q.Fields):len(q.Fields)]
	if grouped(q) {
		if f.groups, err = newGroups(sc, q); err != nil {
			return nil, err
		}
		needed = slices.Clone(q.GroupBy)
		f.unordered = true
		for _, x := range f.groups.totals {
			if fn, p, _ := aql.SplitAggregate(x); p != "" {
				needed = append(needed, p)
				of, err := sc.resolve(p)
				if err != nil {
					return nil, err
				}
				if of.Type == "FLOAT" && (fn == "SUM" || fn == "AVG") {
					f.unordered = false // rounding depends on it
				}
			}
		}
	} else {
		for _, o := range q.Order {
			needed = append(needed, o.By)
		}
		for _, x := range needed {
			if _, err := sc.resolve(x); err != nil {
				return nil, err
			}
		}
	}
	if err := prepare(q.Where, sc.resolve); err != nil {
		return nil, err
	}
	want := 0
	if q.Limit > 0 && q.Order == nil && f.groups == nil {
		want = q.Offset + q.Limit
	}
	if !sc.joined() {
		if f.plan, err = f.t.plan(q.Where, want); err == nil {
			f.plan.look = sc.sources[0].look
		}
		return f, err
	}
	for _, j := range q.Joins {
		if err := prepare(j.On, sc.resolve); err != nil {
			return nil, err
		}
	}
	needed = leaves(needed)
	paths := make([]col, len(needed))
	for i, x := range needed {
		if paths[i], err = sc.col(x); err != nil {
			return nil, err
		}
	}
	f.join, err = newJoining(tx, sc, q, paths, f.unordered, want)
	return f, err
}

// item is a result before it is written out. There can be many, so what most do not need
// is apart.
type item struct {
	r    Row // of one source
	by   aql.Value
	rest *rest
}

type rest struct {
	rs   []Row       // of several sources
	more []aql.Value // what else to sort by
}

func (f *find) value(c col, it *item) (aql.Value, error) {
	if f.join != nil {
		return c.of(it.rest.rs)
	}
	if c.calc != nil {
		f.one[0] = it.r
		return c.calc(f.one[:])
	}
	if c.next == nil {
		return it.r[c.at], nil
	}
	return c.get(it.r)
}

// compare orders items by what ORDER BY says.
func (f *find) compare(a, b *item) int {
	for i, o := range f.q.Order {
		x, y := a.by, b.by
		if i > 0 {
			x, y = a.rest.more[i-1], b.rest.more[i-1]
		}
		if c := order(x, y); c != 0 {
			if o.Desc {
				return -c
			}
			return c
		}
	}
	if f.join != nil && !f.join.ordered {
		return f.join.before(a.rest.rs, b.rest.rs)
	}
	return 0
}

func (f *find) run() ([][]any, error) {
	if f.groups != nil {
		return f.runGroups()
	}
	cols := make([]col, len(f.fields))
	for i, name := range f.fields {
		var err error
		if cols[i], err = f.sc.col(name); err != nil {
			return nil, err
		}
	}
	by := make([]col, len(f.q.Order))
	for i, o := range f.q.Order {
		var err error
		if by[i], err = f.sc.col(o.By); err != nil {
			return nil, err
		}
	}
	var items []item
	sorting := len(by) > 0 || f.join != nil && !f.join.ordered
	most := 0 // how many are needed, or 0 for all
	if f.q.Limit > 0 {
		most = f.q.Limit + f.q.Offset
	}
	arrange := func() {
		start := time.Now()
		slices.SortStableFunc(items, func(a, b item) int { return f.compare(&a, &b) })
		f.sort += time.Since(start)
	}
	add := func(it item) error {
		for i, c := range by {
			v, err := f.value(c, &it)
			if err != nil {
				return err
			}
			if i == 0 {
				it.by = v
				continue
			}
			if it.rest == nil {
				it.rest = &rest{}
			}
			it.rest.more = append(it.rest.more, v)
		}
		items = append(items, it)
		switch {
		case most == 0:
		case !sorting && len(items) == most:
			return engine.ErrStop
		case sorting && len(items) >= max(2*most, 10_000): // keep only the best so far
			arrange()
			f.sorted += len(items) - most
			clear(items[most:])
			items = items[:most]
		}
		return nil
	}
	f.sorted, f.sort = 0, 0
	var err error
	if f.join != nil {
		err = f.join.run(func(rs []Row) error { return add(item{rest: &rest{rs: slices.Clone(rs)}}) })
	} else {
		if n := len(f.plan.found); n > 0 {
			items = make([]item, 0, n)
		}
		err = f.each(cols, by, add)
	}
	if err != nil {
		return nil, err
	}
	if sorting {
		f.sorted += len(items)
		arrange()
	}
	items = items[min(f.q.Offset, len(items)):]
	if f.q.Limit > 0 && len(items) > f.q.Limit {
		items = items[:f.q.Limit]
	}
	f.returned = len(items)
	if len(items) == 0 {
		return nil, nil
	}
	out := make([][]any, len(items))
	cells := make([]any, len(items)*len(cols))
	for j := range items {
		row := cells[:len(cols):len(cols)]
		cells = cells[len(cols):]
		for i, c := range cols {
			v, err := f.value(c, &items[j])
			if err != nil {
				return nil, err
			}
			row[i] = v.V
		}
		out[j] = row
	}
	return out, nil
}

// each reads the fields needed of the records of one source.
func (f *find) each(cols, by []col, add func(item) error) error {
	want := make([]bool, len(f.t.Fields))
	for _, list := range [][]col{cols, by} {
		for _, c := range list {
			for _, l := range c.leaves() {
				want[l.at] = true
			}
		}
	}
	width := len(f.t.Fields)
	space := make(Row, max(1, len(f.plan.found))*width)
	made := width
	return f.plan.run(func(b []byte) error {
		if len(space) < width {
			made = min(2*made, 64*width)
			space = make(Row, made)
		}
		r, err := f.t.pick(space[:width:width], b, want)
		space = space[width:]
		if err != nil {
			return err
		}
		return add(item{r: r})
	})
}

// Find returns the names of the results and the matching rows.
func Find(tx *engine.Tx, branch string, q aql.Find) ([]string, [][]any, error) {
	if q.Union != nil {
		u, err := newUnion(tx, branch, q)
		if err != nil {
			return nil, nil, err
		}
		rows, err := u.run()
		return u.names, rows, err
	}
	f, err := newFind(tx, branch, q)
	if err != nil {
		return nil, nil, err
	}
	rows, err := f.run()
	return f.names, rows, err
}
