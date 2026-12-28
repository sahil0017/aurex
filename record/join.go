package record

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// A joining finds the combinations of records that satisfy all the conditions of a FIND
// with JOIN. It takes one source at a time, and for each combination so far finds the
// records of the next that go with it. As with plans, how it does that affects speed and
// never results: combinations come in the order of their primary keys, first source
// first, or are sorted into it.
type joining struct {
	tx      *engine.Tx
	sc      *scope
	steps   []*step
	ordered bool     // the steps are in the order written, so the results need no sorting
	want    [][]bool // the fields needed of each source

	cost, size float64 // as estimated
	advice     string
	saves      *step // the one whose records it would save reading, if not for a condition on them alone

	now  []Row // the combination being made. A missing source is nil
	emit func([]Row) error
	done bool // emit has had enough

	at     int // the step being timed
	since  time.Time
	checks int
}

// sources is a set of them, as bits.
type sources uint32

func (s sources) has(i int) bool { return s&(1<<i) != 0 }

// clause is a condition that must hold, with the sources it mentions.
type clause struct {
	e    aql.Expr
	uses sources
}

// equality is a clause that sets a field of one source equal to one of another.
type equality struct {
	c          *aql.Comparison
	mine, from col
	exact      bool // equal values have the same encoding
	distinct   int  // about how many values the field with more of them has
}

type how int

const (
	byKey   how = iota // look up its primary key
	byIndex            // look up entries that start with known values
	byHash             // read it once into a table in memory
	byLoop             // read it once, and compare all of it each time
)

// step adds a source.
type step struct {
	src  int
	left bool
	p    *plan // reads the source by itself, with the conditions on it alone

	how    how
	eq     []equality // those used to find records
	index  int
	consts []*aql.Comparison // by position in the index, where nil means the next of eq
	on     []clause          // that decide a match, beyond eq
	after  []clause          // that decide the result, once the source may be missing

	estimate       float64
	known          test
	fits, survives []rowTest
	table          map[string][]Row
	all            []Row
	key            []byte
	made           int
	took           time.Duration
}

type rowTest = func([]Row) (aql.Truth, error)

func split(e aql.Expr, out []aql.Expr) []aql.Expr {
	if a, ok := e.(aql.And); ok {
		return split(a.R, split(a.L, out))
	}
	if e == nil {
		return out
	}
	return append(out, e)
}

func join(es []aql.Expr) (out aql.Expr) {
	for _, e := range es {
		if out == nil {
			out = e
		} else {
			out = aql.And{L: out, R: e}
		}
	}
	return out
}

// uses finds the sources that a clean condition mentions.
func (sc *scope) uses(e aql.Expr) (s sources) {
	_ = e.Walk(func(c *aql.Comparison) error {
		names := []string{c.Field}
		if c.Other != "" {
			names = append(names, c.Other)
		}
		for _, name := range leaves(names) {
			i, _ := sc.at(name)
			s |= 1 << i
		}
		return nil
	})
	return s
}

// within rewrites a condition on one source for use on its records.
func (sc *scope) within(e aql.Expr) aql.Expr {
	switch e := e.(type) {
	case aql.And:
		return aql.And{L: sc.within(e.L), R: sc.within(e.R)}
	case aql.Or:
		return aql.Or{L: sc.within(e.L), R: sc.within(e.R)}
	case aql.Not:
		return aql.Not{X: sc.within(e.X)}
	}
	c := *e.(*aql.Comparison)
	bare := func(name string) string {
		name, _ = aql.MapLeaves(name, func(leaf string) (string, error) { _, rest := sc.at(leaf); return rest, nil })
		return name
	}
	c.Field = bare(c.Field)
	if c.Other != "" {
		c.Other = bare(c.Other)
	}
	return &c
}

// needs reports whether a clause can be true only if source i is there.
func (c clause) needs(i int) bool {
	if !c.uses.has(i) {
		return false
	}
	if x, ok := c.e.(*aql.Comparison); ok {
		return x.Op != "IS NULL"
	}
	return c.uses == 1<<i && c.e.Eval(func(string) aql.Value { return aql.Value{} }) != aql.True
}

// newJoining plans a FIND whose names are clean and whose conditions are prepared. The
// paths are those of every field needed for the results. unordered means that the order
// of the results does not matter, and want is how many are needed, or 0 for all.
func newJoining(tx *engine.Tx, sc *scope, q aql.Find, paths []col, unordered bool, want int) (*joining, error) {
	n := len(sc.sources)
	var must []clause // of every result
	for _, e := range split(q.Where, nil) {
		must = append(must, clause{e, sc.uses(e)})
	}
	left := make([][]clause, n) // the conditions of each LEFT JOIN
	isLeft := make([]bool, n)
	for i, j := range q.Joins {
		at := i + 1
		for _, e := range split(j.On, nil) {
			c := clause{e, sc.uses(e)}
			if c.uses>>(at+1) != 0 {
				return nil, fmt.Errorf("the condition %s is on a collection that is joined later; move it to that JOIN", e)
			}
			if j.Left {
				left[at] = append(left[at], c)
			} else {
				must = append(must, c)
			}
		}
		isLeft[at] = j.Left
	}
	// A LEFT JOIN whose missing records would be ruled out anyway is a plain one.
	for changed := true; changed; {
		changed = false
		for i := range isLeft {
			if isLeft[i] && slices.ContainsFunc(must, func(c clause) bool { return c.needs(i) }) {
				must = append(must, left[i]...)
				isLeft[i], left[i], changed = false, nil, true
			}
		}
	}
	var optional sources
	for i, l := range isLeft {
		if l {
			optional |= 1 << i
		}
	}

	// Conditions on one source are left to its plan.
	b := &builder{tx: tx, sc: sc, isLeft: isLeft, unordered: unordered, want: want, plans: make([]*plan, n), size: make([]float64, n), rows: make([]float64, n), left: left}
	for i, s := range sc.sources {
		var own []aql.Expr
		keep := func(cs []clause) (rest []clause) {
			for _, c := range cs {
				if c.uses == 1<<i {
					own = append(own, sc.within(c.e))
				} else {
					rest = append(rest, c)
				}
			}
			return rest
		}
		if isLeft[i] {
			left[i] = keep(left[i])
		} else {
			must = keep(must)
		}
		p, err := s.t.plan(join(own), 0)
		if err != nil {
			return nil, err
		}
		p.look = s.look
		b.plans[i] = p
		all, err := s.t.c.Estimate(nil, nil)
		if err != nil {
			return nil, err
		}
		b.size[i] = float64(all)
		b.rows[i] = b.size[i]
		if p.estimate >= 0 && (p.index != nil || p.byKey != nil) {
			b.rows[i] = float64(p.estimate)
		}
		for _, c := range split(p.check, nil) {
			if x, ok := c.(*aql.Comparison); !ok || !slices.Contains(p.used, x) {
				b.rows[i] *= guess(c)
			}
		}
	}
	for _, c := range must {
		if c.uses&optional != 0 {
			b.after = append(b.after, c)
		} else {
			b.must = append(b.must, c)
		}
	}

	// Plain joins can be done in any order, and LEFT ones after them in the order
	// written, since their conditions are only on what comes before.
	var plain, last []int
	for i := range n {
		if isLeft[i] {
			last = append(last, i)
		} else {
			plain = append(plain, i)
		}
	}
	best, err := b.build(append(slices.Clone(plain), last...))
	if err != nil {
		return nil, err
	}
	for _, first := range plain {
		order := []int{first}
		var have sources = 1 << first
		rows := b.rows[first]
		for len(order) < len(plain) {
			var next *step
			var nextCost, nextRows float64
			for _, i := range plain {
				if have.has(i) {
					continue
				}
				s, cost, out, err := b.step(i, have, rows, 1, b.must, false)
				if err != nil {
					return nil, err
				}
				if next == nil || cost+out < nextCost+nextRows {
					next, nextCost, nextRows = s, cost, out
				}
			}
			order, have, rows = append(order, next.src), have|1<<next.src, nextRows
		}
		j, err := b.build(append(order, last...))
		if err != nil {
			return nil, err
		}
		if j.cost < best.cost {
			best = j
		}
	}

	// Which fields are needed.
	best.want = make([][]bool, n)
	for i, s := range sc.sources {
		best.want[i] = make([]bool, len(s.t.Fields))
		if !best.ordered && !unordered {
			for _, at := range s.t.pks {
				best.want[i][at] = true
			}
		}
	}
	for _, p := range paths {
		best.want[p.src][p.at] = true
	}
	for _, s := range best.steps {
		for _, x := range s.eq {
			best.want[x.mine.src][x.mine.at] = true
			best.want[x.from.src][x.from.at] = true
		}
		var err error
		if s.known, err = s.p.known(); err != nil {
			return nil, err
		}
		if s.fits, err = best.compile(s.on); err != nil {
			return nil, err
		}
		if s.survives, err = best.compile(s.after); err != nil {
			return nil, err
		}
	}
	return best, best.advise(b)
}

// known compiles all the conditions of a plan, for records reached another way.
func (p *plan) known() (test, error) {
	if p.where == nil {
		return nil, nil
	}
	return p.look.compile(p.where)
}

// guess is the share of records thought to satisfy a condition of which nothing is known.
func guess(e aql.Expr) float64 {
	switch e := e.(type) {
	case aql.And:
		return guess(e.L) * guess(e.R)
	case aql.Or:
		return min(1, guess(e.L)+guess(e.R))
	case aql.Not:
		return 1 - guess(e.X)/2
	case *aql.Comparison:
		if e.Op == "=" || e.Op == "IS NULL" {
			return 0.1
		}
	}
	return 0.33
}

// builder works out steps and what they cost.
type builder struct {
	tx          *engine.Tx
	sc          *scope
	unordered   bool
	want        int
	plans       []*plan
	size, rows  []float64 // of each source: records, and those its own conditions leave
	must, after []clause
	left        [][]clause
	isLeft      []bool
}

// What reading a record costs compared with keeping it in a table, and with comparing it.
const (
	keepCost    = 2
	compareCost = 0.3
)

func (b *builder) build(order []int) (*joining, error) {
	j, err := b.try(order, 1)
	// If only the first results are needed, looking up a few records can be better than
	// reading all of them, which costs the same however few are used.
	if err == nil && b.want > 0 && j.ordered && j.size > float64(b.want) {
		return b.try(order, float64(b.want)/j.size)
	}
	return j, err
}

// try plans the steps in an order, when only a share of the combinations will be made.
func (b *builder) try(order []int, share float64) (*joining, error) {
	j := &joining{tx: b.tx, sc: b.sc, ordered: slices.IsSorted(order)}
	first := &step{src: order[0], p: b.plans[order[0]], how: byLoop, estimate: b.rows[order[0]]}
	j.steps = append(j.steps, first)
	var have sources = 1 << order[0]
	rows := first.estimate
	cost := b.scan(order[0]) * share
	var added sources = have
	for _, i := range order[1:] {
		on := b.must
		if b.isLeft[i] {
			on = b.left[i]
		}
		s, c, out, err := b.step(i, have, rows, share, on, b.isLeft[i])
		if err != nil {
			return nil, err
		}
		have |= 1 << i
		for _, c := range b.after {
			if c.uses&^have == 0 && c.uses&^added != 0 {
				s.after = append(s.after, c)
				out *= guess(c.e)
			}
		}
		added = have
		cost += c
		s.estimate, rows = out, out
		j.steps = append(j.steps, s)
	}
	if !j.ordered && !b.unordered {
		cost += rows * keepCost
	}
	j.cost, j.size = cost, rows
	return j, nil
}

// scan is the cost of reading a source by itself.
func (b *builder) scan(i int) float64 {
	if p := b.plans[i]; p.estimate >= 0 && p.index != nil {
		return float64(p.estimate) * (entryCost + lookCost)
	} else if p.estimate >= 0 && p.byKey != nil {
		return float64(p.estimate)
	}
	return b.size[i]
}

// step finds the best way to add a source to those there are, for each of rows
// combinations, of which a share will be made. It returns the cost and how many
// combinations there would be in all.
func (b *builder) step(i int, have sources, rows, share float64, on []clause, left bool) (*step, float64, float64, error) {
	s := &step{src: i, left: left, p: b.plans[i]}
	t := b.sc.sources[i].t
	var eqs []equality
	out := rows * b.rows[i]
	var residual []clause
	for _, c := range on {
		if c.uses&^(have|1<<i) != 0 || !left && !c.uses.has(i) {
			continue // done at another step
		}
		x, ok, err := b.equality(c, i)
		if err != nil {
			return nil, 0, 0, err
		}
		if !ok {
			residual = append(residual, c)
			out *= 0.33
			continue
		}
		eqs = append(eqs, x)
		out /= float64(x.distinct)
	}
	all := rows
	rows *= share
	exact := slices.DeleteFunc(slices.Clone(eqs), func(x equality) bool { return !x.exact })
	// rest are the clauses that the equalities used do not ensure.
	rest := func(used []equality, sure bool) []clause {
		cs := slices.Clone(residual)
		for _, x := range eqs {
			if !sure || !slices.ContainsFunc(used, func(u equality) bool { return u.c == x.c }) {
				cs = append(cs, clause{x.c, b.sc.uses(x.c)})
			}
		}
		return cs
	}
	cost := math.Inf(1)
	try := func(h how, c float64, eq []equality, sure bool) bool {
		if c >= cost {
			return false
		}
		cost = c
		s.how, s.eq, s.on = h, eq, rest(eq, sure)
		return true
	}
	read := b.scan(i) + b.rows[i]*keepCost
	try(byLoop, read+rows*b.rows[i]*compareCost, nil, true)
	if len(exact) > 0 {
		try(byHash, read+rows*(1+compareCost*b.rows[i]/float64(exact[0].distinct)), exact, true)
	}
	for _, x := range exact {
		if x.mine.next == nil && x.mine.at == t.pk {
			try(byKey, rows*lookCost, []equality{x}, true)
		}
	}
	cs := conjuncts(b.plans[i].where, nil)
	by := t.columns
	if t.pk < 0 {
		by = append(by[:len(by):len(by)], t.pks) // which serves as an index does
	}
	for at, columns := range by {
		var eq []equality
		var consts []*aql.Comparison
		found := b.size[i]
		for _, f := range columns {
			if k := slices.IndexFunc(exact, func(x equality) bool { return x.mine.next == nil && x.mine.at == f }); k >= 0 {
				eq, consts = append(eq, exact[k]), append(consts, nil)
				found /= float64(exact[k].distinct)
			} else if c, _, _ := t.bounds(cs, t.Fields[f].Name); c != nil {
				consts = append(consts, c)
				found *= 0.1
			} else {
				break
			}
		}
		if at == len(t.columns) {
			if len(eq) > 0 && try(byKey, rows*(lookCost+found), eq, false) {
				s.consts = consts
			}
		} else if len(eq) > 0 && try(byIndex, rows*(lookCost+found*(entryCost+lookCost)), eq, false) {
			s.index, s.consts = at, consts
		}
	}
	if left {
		out = max(out, all)
	}
	return s, cost, out, nil
}

// equality describes a clause that is one between source i and others.
func (b *builder) equality(cl clause, i int) (x equality, ok bool, err error) {
	c, is := cl.e.(*aql.Comparison)
	if !is || c.Op != "=" || c.Other == "" || cl.uses == 1<<i || !cl.uses.has(i) || aql.IsCalc(c.Field) || aql.IsCalc(c.Other) {
		return
	}
	mine, from := c.Field, c.Other
	if at, _ := b.sc.at(mine); at != i {
		mine, from = from, mine
	}
	x.c = c
	if x.mine, err = b.sc.col(mine); err != nil {
		return
	}
	if x.from, err = b.sc.col(from); err != nil {
		return
	}
	m, err := b.sc.resolve(mine)
	if err != nil {
		return
	}
	f, err := b.sc.resolve(from)
	if err != nil {
		return
	}
	x.exact = m.Type == f.Type && m.Places == f.Places
	d1, err := b.distinct(x.mine)
	if err != nil {
		return
	}
	d2, err := b.distinct(x.from)
	x.distinct = max(d1, d2, 1)
	return x, true, err
}

// distinct estimates how many values a field has.
func (b *builder) distinct(c col) (int, error) {
	t, p := b.sc.sources[c.src].t, c.path
	for p.next != nil {
		t, p = p.via.t, p.next
	}
	n, err := t.c.Estimate(nil, nil)
	if err != nil || p.at == t.pk {
		return n, err
	}
	for i, x := range t.Indexes {
		if x.Unique && len(x.Fields) == 1 && t.columns[i][0] == p.at {
			return n, nil
		}
	}
	if t.Fields[p.at].References != "" {
		o, err := t.follow(&t.Fields[p.at])
		if err != nil {
			return 0, err
		}
		m, err := o.c.Estimate(nil, nil)
		return min(n, m), err
	}
	return n / 10, nil
}

func (c col) of(now []Row) (aql.Value, error) {
	if c.calc != nil {
		return c.calc(now)
	}
	r := now[c.src]
	if r == nil {
		return aql.Value{}, nil
	}
	return c.get(r)
}

func (j *joining) need(c col) {
	for _, l := range c.leaves() {
		j.want[l.src][l.at] = true
	}
}

// compile prepares conditions on combinations, and notes the fields they need.
func (j *joining) compile(cs []clause) (out []rowTest, err error) {
	for _, c := range cs {
		t, err := compile(c.e, func(c *aql.Comparison) (rowTest, error) {
			a, err := j.sc.col(c.Field)
			if err != nil {
				return nil, err
			}
			j.need(a)
			if c.Other == "" {
				return func(now []Row) (aql.Truth, error) {
					v, err := a.of(now)
					return c.Test(v), err
				}, nil
			}
			b, err := j.sc.col(c.Other)
			if err != nil {
				return nil, err
			}
			j.need(b)
			return func(now []Row) (aql.Truth, error) {
				v, err := a.of(now)
				if err != nil {
					return aql.Unknown, err
				}
				w, err := b.of(now)
				return c.TestBoth(v, w), err
			}, nil
		})
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// run calls emit for each result. The rows are valid only during the call; their
// contents stay so. If emit returns ErrStop, no more are found.
func (j *joining) run(emit func([]Row) error) error {
	j.emit, j.done, j.at, j.since = emit, false, 0, time.Now()
	j.now = make([]Row, len(j.sc.sources))
	for _, s := range j.steps {
		s.made, s.took, s.table, s.all = 0, 0, nil, nil
	}
	defer j.lap(0)
	if s := j.saves; s != nil {
		defer func() { wasted(j.tx, func() string { return j.advice }, s.p.reached, j.steps[len(j.steps)-1].made) }()
	}
	// Those read once are read first, as reading them later would be inside another
	// search, and because an empty one ends it all.
	for i, s := range j.steps[1:] {
		if s.how != byHash && s.how != byLoop {
			continue
		}
		was := j.lap(i + 1)
		err := j.keep(s)
		j.lap(was)
		if err != nil {
			return err
		}
		if !s.left && s.p.matched == 0 {
			return nil
		}
	}
	first := j.steps[0]
	return first.p.run(func(b []byte) error {
		r, err := j.pick(first.src, b)
		if err != nil {
			return err
		}
		first.made++
		j.now[first.src] = r
		return j.next(1)
	})
}

// lap charges the time since the last call to the step that was running, for EXPLAIN
// ANALYZE, and says which runs now.
func (j *joining) lap(i int) (was int) {
	was = j.at
	if j.tx.Timed {
		now := time.Now()
		j.steps[was].took += now.Sub(j.since)
		j.at, j.since = i, now
	}
	return was
}

func (j *joining) pick(src int, b []byte) (Row, error) {
	t := j.sc.sources[src].t
	return t.pick(make(Row, len(t.Fields)), b, j.want[src])
}

// keep reads all the records of a source into memory.
func (j *joining) keep(s *step) error {
	if s.how == byHash {
		s.table = map[string][]Row{}
	}
	return s.p.run(func(b []byte) error {
		r, err := j.pick(s.src, b)
		if err != nil {
			return err
		}
		if s.how == byLoop {
			s.all = append(s.all, r)
			return nil
		}
		s.key = s.key[:0]
		for _, x := range s.eq {
			v, err := x.mine.get(r)
			if err != nil {
				return err
			}
			if v.V == nil {
				return nil // equal to nothing
			}
			s.key = appendExact(s.key, v)
		}
		s.table[string(s.key)] = append(s.table[string(s.key)], r)
		return nil
	})
}

// next adds the records of step i and those after it.
func (j *joining) next(i int) error {
	if i == len(j.steps) {
		err := j.emit(j.now)
		j.done = errors.Is(err, engine.ErrStop)
		return err
	}
	s := j.steps[i]
	was := j.lap(i)
	matched := false
	fit := func(r Row) error {
		// Matching in memory reads no pages, so would not notice being stopped.
		if j.checks++; j.checks%1024 == 0 && j.tx.Stopped() {
			return engine.ErrStopped
		}
		j.now[s.src] = r
		if ok, err := all(s.fits, j.now); err != nil || !ok {
			return err
		}
		matched = true
		return j.with(i, s)
	}
	err := j.matches(s, fit)
	if err == nil && s.left && !matched {
		j.now[s.src] = nil
		err = j.with(i, s)
	}
	j.now[s.src] = nil
	j.lap(was)
	return err
}

func (j *joining) with(i int, s *step) error {
	if ok, err := all(s.survives, j.now); err != nil || !ok {
		return err
	}
	s.made++
	return j.next(i + 1)
}

func all(tests []rowTest, now []Row) (bool, error) {
	for _, t := range tests {
		if v, err := t(now); err != nil || v != aql.True {
			return false, err
		}
	}
	return true, nil
}

// matches calls fit for the records that the step's equalities lead to, in the order of
// their primary keys.
func (j *joining) matches(s *step, fit func(Row) error) error {
	t := j.sc.sources[s.src].t
	take := func(b []byte) error {
		b, err := t.current(b)
		if err != nil {
			return err
		}
		if s.known != nil {
			if v, err := s.known(b); err != nil || v != aql.True {
				return err
			}
		}
		r, err := j.pick(s.src, b)
		if err != nil {
			return err
		}
		return fit(r)
	}
	stored := func(k []byte) error {
		b, err := t.c.Look(k)
		if err != nil {
			return err
		}
		return take(b)
	}
	if s.how == byLoop {
		for _, r := range s.all {
			if err := fit(r); err != nil {
				return err
			}
		}
		return nil
	}
	var values [4]aql.Value
	vs := values[:0]
	for _, x := range s.eq {
		v, err := x.from.of(j.now)
		if err != nil || v.V == nil {
			return err // a missing value is equal to nothing
		}
		vs = append(vs, v)
	}
	switch s.how {
	case byKey:
		if t.pk < 0 {
			var key []byte
			for _, c := range s.consts {
				if c != nil {
					key = appendPart(key, c.Value)
				} else {
					key, vs = appendPart(key, vs[0]), vs[1:]
				}
			}
			within := startingWith(key)
			err := t.c.Each(within.start, within.end, func(_, b []byte) error { return take(b) })
			if err == nil && j.done {
				return engine.ErrStop
			}
			return err
		}
		err := stored(t.key(vs[0]))
		if errors.Is(err, engine.ErrNotFound) {
			return nil
		}
		return err
	case byHash:
		s.key = s.key[:0]
		for _, v := range vs {
			s.key = appendExact(s.key, v)
		}
		for _, r := range s.table[string(s.key)] {
			if err := fit(r); err != nil {
				return err
			}
		}
		return nil
	}
	prefix := make([]byte, 0, 48)
	for _, c := range s.consts {
		if c != nil {
			prefix = t.appendField(prefix, c.Value)
		} else {
			prefix, vs = t.appendField(prefix, vs[0]), vs[1:]
		}
	}
	// Entries that agree on only some of the index's fields are not in the order of
	// the primary keys.
	within := startingWith(prefix)
	if len(s.consts) < len(t.Indexes[s.index].Fields) {
		var keys [][]byte
		if err := t.leads(s.index, within, func(k []byte) error { keys = append(keys, k); return nil }); err != nil {
			return err
		}
		slices.SortFunc(keys, bytes.Compare)
		for _, k := range keys {
			if err := stored(k); err != nil {
				return err
			}
		}
		return nil
	}
	err := t.leads(s.index, within, stored)
	if err == nil && j.done {
		return engine.ErrStop // Each reports stopping as success
	}
	return err
}

// before orders results by the primary keys of their sources, with missing ones first.
func (j *joining) before(a, b []Row) int {
	for i, s := range j.sc.sources {
		if a[i] == nil || b[i] == nil {
			if a[i] != nil {
				return 1
			}
			if b[i] != nil {
				return -1
			}
			continue
		}
		for _, at := range s.t.pks {
			if c := order(a[i][at], b[i][at]); c != 0 {
				return c
			}
		}
	}
	return 0
}

func about2(f float64) (n int, rough bool) { return int(min(math.Round(f), 1e15)), true }

func (j *joining) explain() []Step {
	texts := func(cs []clause) string {
		var out []string
		for _, c := range cs {
			out = append(out, fmt.Sprint(join([]aql.Expr{c.e})))
		}
		return strings.Join(out, " AND ")
	}
	first := j.steps[0]
	out := first.p.steps()
	last := &out[len(out)-1]
	last.Time = max(0, first.took-first.p.reach)
	if last.Estimate < 0 {
		last.Estimate, last.Rough = about2(first.estimate)
	}
	for _, s := range j.steps[1:] {
		src := j.sc.sources[s.src]
		name := aql.Name(src.t.Name)
		if src.name != src.t.Name {
			name += " AS " + aql.Name(src.name)
		}
		var by []string
		eq := s.eq
		if s.how == byIndex || s.consts != nil && s.how == byKey {
			eq = nil
			next := s.eq
			for _, c := range s.consts {
				if c != nil {
					by = append(by, c.String())
				} else {
					by, next = append(by, next[0].c.String()), next[1:]
				}
			}
		}
		for _, x := range eq {
			by = append(by, x.c.String())
		}
		var what string
		switch s.how {
		case byKey:
			what = "for each, look up " + name + " by primary key: "
		case byIndex:
			what = "for each, look up " + name + " by index " + aql.Name(src.t.Indexes[s.index].Name) + ": "
		default:
			steps := s.p.steps()
			spent := s.p.reach + s.p.sift
			s.took = max(0, s.took-spent)
			out = append(out, steps...)
			what = "match with those " + name + " in memory"
			if s.how == byHash {
				what += " by "
			}
		}
		what += strings.Join(by, " AND ")
		var more []string
		if s.p.where != nil && (s.how == byKey || s.how == byIndex) {
			more = append(more, s.p.where.String())
		}
		if len(s.on) > 0 {
			more = append(more, texts(s.on))
		}
		if len(more) > 0 {
			what += ", keeping those where " + strings.Join(more, " AND ")
		}
		if s.left {
			what += "; keep those without a match"
		}
		if len(s.after) > 0 {
			what += "; then only where " + texts(s.after)
		}
		n, rough := about2(s.estimate)
		out = append(out, Step{What: what, Estimate: n, Rough: rough, Actual: s.made, Time: s.took})
	}
	return out
}

// advise suggests an index that would save reading a whole collection to match it with a
// few records of another.
func (j *joining) advise(b *builder) error {
	for _, s := range j.steps {
		if a := s.p.advice(); a != "" {
			j.advice = a
			return nil
		}
	}
	for _, s := range j.steps {
		on := b.must
		if s.left {
			on = b.left[s.src]
		}
		t := b.sc.sources[s.src].t
		if s.p.index != nil || s.p.byKey != nil || s.how == byKey || s.how == byIndex {
			continue // only some of it is read
		}
		for _, c := range on {
			x, ok, err := b.equality(c, s.src)
			if err != nil {
				return err
			}
			if !ok || !x.exact || x.mine.next != nil || b.rows[x.from.src]*10 >= b.size[s.src] ||
				slices.ContainsFunc(t.columns, func(on []int) bool { return on[0] == x.mine.at }) || x.mine.at == t.pks[0] {
				continue
			}
			f := t.Fields[x.mine.at].Name
			j.advice, j.saves = fmt.Sprintf("CREATE INDEX by_%s ON %s (%s)", plain(f), aql.Name(t.Name), aql.Name(f)), s
			return nil
		}
	}
	return nil
}
