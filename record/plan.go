package record

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// A plan decides how to reach the records that may satisfy a condition. The
// condition is always checked again on each record, and records are visited in
// primary key order whatever the plan, so plans affect speed and never results.
type plan struct {
	t     *table
	where aql.Expr
	check aql.Expr // the part of where that reaching a record does not already ensure
	look  *lookup  // for fields reached through references

	// One of these, or none to read everything:
	byKey *span  // primary key range
	index *Index // with entries within
	via   *plan  // referred records, reached first; index is on the reference

	entries  int // the index's position
	within   span
	used     []*aql.Comparison // the conditions that chose the entries
	found    [][]byte          // the primary keys the index leads to, if planning found them all
	how      func() string
	estimate int  // records reached, -1 if unknown
	rough    bool // the estimate is not a count
	matches  int  // how many of the records read are thought to match, if an index told

	// Filled in when run.
	reached, matched int
	reach, sift      time.Duration
}

// Probe is the most index entries counted to plan. Beyond that, their number is
// estimated from the shape of the tree. Neither needs statistics, which could be out
// of date.
const Probe = 1000

// What it costs to reach a record, compared with passing over it while reading them
// all: finding its index entry, and looking it up. Measured on small records in
// memory, where using an index for a fifth of a collection takes as long as reading
// all of it.
const (
	entryCost = 2
	lookCost  = 3
)

// few records cost about as much to read as another plan does to consider.
const few = 10

func conjuncts(e aql.Expr, out []*aql.Comparison) []*aql.Comparison {
	switch e := e.(type) {
	case aql.And:
		return conjuncts(e.R, conjuncts(e.L, out))
	case *aql.Comparison:
		return append(out, e)
	}
	return out
}

// without returns the condition that is left when some of its conjuncts are known to
// be true, or nil if none is.
func without(e aql.Expr, known []*aql.Comparison) aql.Expr {
	switch e := e.(type) {
	case aql.And:
		l, r := without(e.L, known), without(e.R, known)
		if l == nil {
			return r
		}
		if r == nil {
			return l
		}
		return aql.And{L: l, R: r}
	case *aql.Comparison:
		if slices.Contains(known, e) {
			return nil
		}
	}
	return e
}

// clock starts timing a step if times are wanted. The result returns the time taken.
func (t *table) clock() func() time.Duration {
	if !t.tx.Timed {
		return func() time.Duration { return 0 }
	}
	start := time.Now()
	return func() time.Duration { return time.Since(start) }
}

// usable reports whether index order agrees with how the comparison works.
func (t *table) usable(c *aql.Comparison) bool {
	if c.Other != "" || c.List != nil || aql.IsCalc(c.Field) {
		return false
	}
	f, err := t.field(c.Field)
	if err != nil {
		return false
	}
	switch c.Op {
	case "=", "IS NULL", "<", "<=", ">", ">=":
	default:
		return false
	}
	if d, ok := c.Value.V.(aql.Decimal); ok && d.Places != f.Places {
		return false // it lies between two values the field can have
	}
	_, isFloat := c.Value.V.(float64)
	return !(isFloat && f.Type == "INT")
}

// bounds finds what the conditions fix about one field.
func (t *table) bounds(cs []*aql.Comparison, field string) (eq, lo, hi *aql.Comparison) {
	for _, c := range cs {
		if c.Field != field || !t.usable(c) {
			continue
		}
		switch c.Op {
		case "=", "IS NULL":
			eq = c
		case ">", ">=":
			lo = c
		case "<", "<=":
			hi = c
		}
	}
	return
}

func texts(cs ...*aql.Comparison) string {
	var out []string
	for _, c := range cs {
		if c != nil {
			out = append(out, c.String())
		}
	}
	return strings.Join(out, " AND ")
}

// cost compares plans.
func (p *plan) cost() int {
	if p.index == nil {
		return p.estimate
	}
	return p.estimate * (entryCost + lookCost)
}

// count sets the estimate by counting what the plan reaches. It gives up at limit,
// except that at Probe it estimates the rest. For an index it keeps the primary keys,
// so that they need not be found again.
func (p *plan) count(limit int) error {
	took := p.t.clock()
	n := 0
	var found [][]byte
	if p.index != nil {
		found = make([][]byte, 0, few+1)
	}
	step := func(k []byte) error {
		if p.index != nil {
			found = append(found, k)
		}
		if n++; n >= limit {
			return engine.ErrStop
		}
		return nil
	}
	var err error
	if p.index == nil {
		err = p.t.c.Each(p.byKey.start, p.byKey.end, func(k, _ []byte) error { return step(k) })
	} else {
		err = p.each(step)
	}
	if n < limit {
		p.found, p.reach = found, took()
	}
	p.estimate = n
	if err != nil || n < Probe {
		return err
	}
	p.rough = true
	switch {
	case p.index == nil:
		n, err = p.t.c.Estimate(p.byKey.start, p.byKey.end)
	case p.via == nil:
		var x *layer
		if x, err = p.t.entriesOf(p.entries); err == nil {
			n, err = x.Estimate(p.within.start, p.within.end)
		}
	// The records not reached yet are taken to lead to as many.
	case p.via.matches > 0 && p.via.matched > 0:
		n = n * max(p.via.matches, p.via.matched) / p.via.matched
	case p.via.reached > 0:
		n = n * max(p.via.estimate, p.via.reached) / p.via.reached
	}
	p.estimate = max(n, Probe)
	return err
}

// orAll returns the plan, or full if reading everything is likely to be faster. want is
// how many records are needed, or 0 for all that satisfy the condition.
func (p *plan) orAll(full *plan, want int) (*plan, error) {
	if p.index == nil || p.estimate <= few {
		return p, nil
	}
	n, err := p.t.c.Estimate(nil, nil)
	if err != nil {
		return nil, err
	}
	all, looks := n, p.estimate
	if want > 0 && without(p.where, p.used) == nil { // each record reached is a match
		looks = min(looks, want)
		all = min(all, want*(n/p.estimate+1))
	}
	cost := looks * lookCost
	if p.found == nil {
		cost += p.estimate * entryCost
	}
	if cost <= all {
		return p, nil
	}
	full.estimate, full.rough, full.matches = n, true, p.estimate
	how := full.how
	full.how = func() string {
		return fmt.Sprintf("%s, since index %s leads to %s of them", how(), aql.Name(p.index.Name), about(p.estimate, p.rough))
	}
	return full, nil
}

// about writes an estimate, to two digits if it is rough.
func about(n int, rough bool) string {
	if !rough {
		return fmt.Sprint(n)
	}
	unit := 1
	for n/unit >= 100 {
		unit *= 10
	}
	return fmt.Sprintf("about %d", (n+unit/2)/unit*unit)
}

// plan chooses for a prepared condition. want is how many records are needed, or 0 for
// all that satisfy it.
func (t *table) plan(where aql.Expr, want int) (*plan, error) {
	full := &plan{t: t, where: where, check: where, look: newLookup(t), estimate: -1,
		how: func() string { return "read every record in " + aql.Name(t.Name) }}
	if where == nil {
		return full, nil
	}
	cs := conjuncts(where, nil)
	eq, lo, hi := t.bounds(cs, t.primary().Name)
	if t.pk < 0 {
		eq, lo, hi = nil, nil, nil // see byParts
	}
	if eq != nil && eq.Op == "=" {
		k := t.key(eq.Value)
		return &plan{t: t, where: where, check: where, look: full.look, byKey: &span{k, append(k[:len(k):len(k)], 0)}, estimate: 1,
			how: func() string { return "look up " + aql.Name(t.Name) + " by primary key: " + eq.String() }}, nil
	}
	var best *plan
	fixed := 0 // conditions the best plan uses
	// Counting stops as soon as a plan is known to be worse than the best, so the
	// most promising are considered first.
	consider := func(p *plan, used int) error {
		limit := Probe
		if best != nil {
			limit = min(limit, best.cost()/max(1, (&plan{index: p.index, estimate: 1}).cost())+1)
		}
		if err := p.count(limit); err != nil {
			return err
		}
		if best == nil || p.cost() < best.cost() || p.cost() == best.cost() && used > fixed {
			best, fixed = p, used
		}
		return nil
	}
	type choice struct {
		p    *plan
		used int
	}
	var ranges []choice
	if t.pk < 0 {
		p, used, ranged := t.byParts(where, cs)
		if p != nil && p.estimate == 1 {
			p.look = full.look
			return p, nil
		}
		if p != nil {
			p.look = full.look
			if ranged {
				ranges = append(ranges, choice{p, used})
			} else if err := consider(p, used); err != nil {
				return nil, err
			}
		}
	}
	if lo != nil || hi != nil {
		var s span
		n := 0
		if lo != nil {
			s.start = t.key(lo.Value)
			n++
		}
		if hi != nil {
			s.end = append(t.key(hi.Value), 0)
			n++
		}
		ranges = append(ranges, choice{&plan{t: t, where: where, check: where, look: full.look, byKey: &s,
			how: func() string { return "read a primary key range of " + aql.Name(t.Name) + ": " + texts(lo, hi) }}, n})
	}
	for i := range t.Indexes {
		x := &t.Indexes[i]
		var prefix []byte
		var used []*aql.Comparison
		var s span
		ranged := false
		for _, f := range x.Fields {
			eq, lo, hi := t.bounds(cs, f)
			if eq != nil {
				prefix = t.appendField(prefix, eq.Value)
				used = append(used, eq)
				s = startingWith(prefix)
				continue
			}
			if lo != nil || hi != nil {
				ranged = true
				s = span{append(bytes.Clone(prefix), 1), startingWith(prefix).end} // values that are present
				if lo != nil {
					s.start = t.appendField(bytes.Clone(prefix), lo.Value)
					used = append(used, lo)
				}
				if hi != nil {
					s.end = startingWith(t.appendField(bytes.Clone(prefix), hi.Value)).end
					used = append(used, hi)
				}
			}
			break
		}
		if len(used) == 0 {
			continue
		}
		p := &plan{t: t, where: where, check: where, look: full.look, index: x, entries: i, within: s, used: used,
			how: func() string {
				return "look up " + aql.Name(t.Name) + " by index " + aql.Name(x.Name) + ": " + texts(used...)
			}}
		if ranged {
			ranges = append(ranges, choice{p, len(used)})
		} else if err := consider(p, len(used)); err != nil {
			return nil, err
		}
	}
	if best == nil || best.estimate > few {
		if err := t.through(where, cs, full.look, func(p *plan) error { return consider(p, 0) }); err != nil {
			return nil, err
		}
	}
	for _, c := range ranges {
		if best != nil && best.estimate <= few {
			break
		}
		if err := consider(c.p, c.used); err != nil {
			return nil, err
		}
	}
	if best == nil {
		return full, nil
	}
	return best.orAll(full, want)
}

// byParts plans to read by a primary key of several fields, of which conditions fix the
// first ones, and perhaps a range of the next. The estimate is 1 if they fix them all.
func (t *table) byParts(where aql.Expr, cs []*aql.Comparison) (p *plan, used int, ranged bool) {
	var by []*aql.Comparison
	var prefix []byte
	var s span
	for _, at := range t.pks {
		eq, lo, hi := t.bounds(cs, t.Fields[at].Name)
		if eq != nil && eq.Op == "=" {
			prefix = appendPart(prefix, eq.Value)
			by = append(by, eq)
			s = startingWith(prefix)
			continue
		}
		if lo == nil && hi == nil {
			break
		}
		ranged = true
		s = span{prefix, startingWith(prefix).end}
		if lo != nil {
			s.start = appendPart(bytes.Clone(prefix), lo.Value)
			by = append(by, lo)
		}
		if hi != nil {
			s.end = startingWith(appendPart(bytes.Clone(prefix), hi.Value)).end
			by = append(by, hi)
		}
		break
	}
	if by == nil {
		return nil, 0, false
	}
	p = &plan{t: t, where: where, check: where, byKey: &s,
		how: func() string {
			return "look up " + aql.Name(t.Name) + " by the start of its primary key: " + texts(by...)
		}}
	if !ranged && len(by) == len(t.pks) {
		p.byKey, p.estimate = &span{prefix, append(prefix[:len(prefix):len(prefix)], 0)}, 1
		p.how = func() string { return "look up " + aql.Name(t.Name) + " by primary key: " + texts(by...) }
	}
	return p, len(by), ranged
}

// through offers plans that start from the records referred to, when conditions on
// those are selective.
func (t *table) through(where aql.Expr, cs []*aql.Comparison, look *lookup, offer func(*plan) error) error {
	for i := range t.Fields {
		f := &t.Fields[i]
		if f.References == "" {
			continue
		}
		var there aql.Expr
		var used []*aql.Comparison
		for _, c := range cs {
			rest, ok := strings.CutPrefix(c.Field, f.Name+aql.PathSep)
			if !ok || c.Other != "" || c.Op == "IS NULL" { // a missing reference makes every field missing
				continue
			}
			used = append(used, c)
			d := &aql.Comparison{Field: rest, Op: c.Op, Value: c.Value, List: c.List}
			if there == nil {
				there = d
			} else {
				there = aql.And{L: there, R: d}
			}
		}
		if there == nil {
			continue
		}
		o, err := t.follow(f)
		if err != nil {
			return err
		}
		via, err := o.plan(there, 0)
		if err != nil {
			return err
		}
		if via.estimate < 0 || via.estimate >= Probe {
			continue
		}
		name := refIndex(f.Name)
		at := slices.IndexFunc(t.Indexes, func(x Index) bool { return x.Name == name })
		p := &plan{t: t, where: where, check: without(where, used), look: look, via: via, index: &t.Indexes[at], entries: at, used: used,
			how: func() string {
				return "look up " + aql.Name(t.Name) + " by " + aql.Name(f.Name) + ", for each of those " + aql.Name(o.Name)
			}}
		if err := offer(p); err != nil {
			return err
		}
	}
	return nil
}

// run calls fn for each record that satisfies the condition, in key order. The
// record is in the present format, and valid only during the call. fn must not
// change the collection.
func (p *plan) run(fn func(b []byte) error) error {
	p.reached, p.matched, p.sift = 0, 0, 0
	var ok test
	if p.check != nil {
		var err error
		if ok, err = p.look.compile(p.check); err != nil {
			return err
		}
	}
	visit := func(_, b []byte) error {
		p.reached++
		if len(b) == 0 || b[0] != rowFormat || len(b) < p.t.first {
			var err error
			if b, err = p.t.current(b); err != nil {
				return err
			}
		}
		if ok != nil {
			if v, err := ok(b); err != nil || v != aql.True {
				return err
			}
		}
		p.matched++
		return fn(b)
	}
	took := p.t.clock()
	defer func() { p.sift = took() }()
	if p.index == nil && p.byKey == nil && p.where != nil {
		defer func() { wasted(p.t.tx, p.advice, p.reached, p.matched) }()
	}
	if p.index == nil {
		var s span
		if p.byKey != nil {
			s = *p.byKey
		}
		if p.byKey != nil && len(s.start) > 0 && len(s.end) == len(s.start)+1 && s.end[len(s.start)] == 0 && bytes.HasPrefix(s.end, s.start) { // one key
			b, err := p.t.c.Look(s.start)
			if errors.Is(err, engine.ErrNotFound) {
				return nil
			}
			if err == nil {
				err = visit(nil, b)
			}
			if errors.Is(err, engine.ErrStop) {
				return nil
			}
			return err
		}
		return p.t.c.Each(s.start, s.end, visit)
	}
	keys, err := p.keys()
	if err != nil {
		return err
	}
	took = p.t.clock()
	for _, k := range keys {
		b, err := p.t.c.Look(k)
		if err != nil {
			return fmt.Errorf("%w: index %s of %s: %v", engine.ErrCorrupt, p.index.Name, p.t.Name, err)
		}
		if err := visit(k, b); errors.Is(err, engine.ErrStop) {
			return nil
		} else if err != nil {
			return err
		}
	}
	return nil
}

// leads calls fn with the primary key in each entry of an index within a range.
func (t *table) leads(index int, in span, fn func(k []byte) error) error {
	x, err := t.entriesOf(index)
	if err != nil {
		return err
	}
	columns := t.columns[index]
	return x.Each(in.start, in.end, func(e, _ []byte) error { return fn(t.primaryIn(columns, e)) })
}

// each calls fn with the primary key in each index entry the plan reaches, until it
// returns ErrStop.
func (p *plan) each(fn func(k []byte) error) error {
	if p.via == nil {
		return p.t.leads(p.entries, p.within, fn)
	}
	o := p.via.t
	return p.via.run(func(b []byte) error {
		id, err := o.value(b, o.pk)
		if err != nil {
			return err
		}
		s := startingWith(p.t.appendField(nil, id))
		stopped := false
		err = p.t.leads(p.entries, s, func(k []byte) error {
			err := fn(k)
			stopped = errors.Is(err, engine.ErrStop)
			return err
		})
		if stopped {
			return engine.ErrStop // Each reports stopping as success
		}
		return err
	})
}

// keys returns the primary keys an index leads to, in order.
func (p *plan) keys() ([][]byte, error) {
	out := p.found
	if out == nil {
		took := p.t.clock()
		err := p.each(func(k []byte) error { out = append(out, k); return nil })
		if err != nil {
			return nil, err
		}
		p.reach = took()
	}
	slices.SortFunc(out, bytes.Compare)
	return slices.CompactFunc(out, bytes.Equal), nil
}

// Step is one line of an explanation. Counts of -1 are unknown.
type Step struct {
	What             string
	Estimate, Actual int
	Time             time.Duration
	Rough            bool // the estimate is not a count
}

// Estimated writes the estimate.
func (s Step) Estimated() any {
	if s.Rough {
		return about(s.Estimate, true)
	}
	return s.Estimate
}

func (p *plan) steps() []Step {
	var out []Step
	if p.via != nil {
		out = p.via.steps()
	}
	if p.index != nil {
		out = append(out, Step{p.how(), p.estimate, p.reached, p.reach, p.rough})
	}
	what := p.how()
	if p.index != nil {
		what = "read those records"
	}
	if p.where != nil {
		what += ", keeping those where " + p.where.String()
	}
	est := -1
	if p.index == nil {
		est = p.estimate
	}
	return append(out, Step{what, est, p.matched, p.sift, p.rough && p.index == nil})
}

// advice suggests an index when every record of a collection has to be read.
func (p *plan) advice() string {
	for q := p; q != nil; q = q.via {
		if q.index != nil || q.byKey != nil || q.where == nil {
			continue
		}
		var eq, rng []string
		var far string
		for _, c := range conjuncts(q.where, nil) {
			if aql.IsCalc(c.Field) || c.List != nil {
				continue
			}
			head, rest, isPath := strings.Cut(c.Field, aql.PathSep)
			if isPath {
				f, err := q.t.field(head)
				if err != nil || c.Other != "" || strings.Contains(rest, aql.PathSep) || c.Op != "=" || far != "" {
					continue
				}
				o, err := q.t.follow(f)
				if err == nil && !slices.ContainsFunc(o.Indexes, func(x Index) bool { return x.Fields[0] == rest }) {
					far = fmt.Sprintf("CREATE INDEX by_%s ON %s (%s)", plain(rest), aql.Name(f.References), aql.Name(rest))
				}
				continue
			}
			if !q.t.usable(c) || slices.Contains(eq, c.Field) || slices.Contains(rng, c.Field) {
				continue
			}
			if c.Op == "=" || c.Op == "IS NULL" {
				eq = append(eq, c.Field)
			} else {
				rng = append(rng, c.Field)
			}
		}
		if len(rng) > 0 {
			eq = append(eq, rng[0]) // only one range can use an index
		}
		if slices.ContainsFunc(q.t.Indexes, func(x Index) bool { return slices.Equal(x.Fields, eq) }) {
			return "" // it was considered, and leads to too many records
		}
		if len(eq) > 0 {
			var fs []string
			for _, f := range eq {
				fs = append(fs, aql.Name(f))
			}
			return fmt.Sprintf("CREATE INDEX by_%s ON %s (%s)", plain(strings.Join(eq, "_")), aql.Name(q.t.Name), strings.Join(fs, ", "))
		}
		return far
	}
	return ""
}

// wasted reports a read that an index would have made much shorter.
func wasted(tx *engine.Tx, advice func() string, read, kept int) {
	if tx.Wasted == nil || read < 200 || kept*10 > read {
		return
	}
	if a := advice(); a != "" {
		tx.Wasted(a, read, kept)
	}
}

// StillUseful reports whether an index that was suggested could be made, and is not there.
func StillUseful(tx *engine.Tx, x aql.CreateIndex) (bool, error) {
	if ok, err := Exists(tx, x.Collection); err != nil || !ok {
		return false, err
	}
	t, err := open(tx, "main", x.Collection)
	if err != nil {
		return false, err
	}
	for _, f := range x.Fields {
		if _, err := t.field(f); err != nil {
			return false, nil
		}
	}
	return !slices.ContainsFunc(t.Indexes, func(y Index) bool {
		return len(y.Fields) >= len(x.Fields) && slices.Equal(y.Fields[:len(x.Fields)], x.Fields)
	}), nil
}

func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, s)
}

// Explanation is a plan, with what happened if it was run.
type Explanation struct {
	Steps  []Step
	Ran    bool
	Advice string
}

// ExplainFind describes how FIND would run, and runs it if analyze is set.
func ExplainFind(tx *engine.Tx, branch string, q aql.Find, analyze bool) (*Explanation, error) {
	tx.Timed = analyze
	if q.Union != nil {
		u, err := newUnion(tx, branch, q)
		if err != nil {
			return nil, err
		}
		return u.explain(analyze)
	}
	f, err := newFind(tx, branch, q)
	if err != nil {
		return nil, err
	}
	if analyze {
		if _, err := f.run(); err != nil {
			return nil, err
		}
	}
	return f.explain(analyze), nil
}

func (f *find) explain(analyze bool) *Explanation {
	x, q := &Explanation{Ran: analyze}, f.q
	if f.join != nil {
		x.Steps, x.Advice = f.join.explain(), f.join.advice
	} else {
		x.Steps, x.Advice = f.plan.steps(), f.plan.advice()
	}
	x.Steps = append(slices.Clone(f.first), x.Steps...)
	step := func(what string, actual int, took time.Duration) {
		x.Steps = append(x.Steps, Step{What: what, Estimate: -1, Actual: actual, Time: took})
	}
	if f.groups != nil {
		step(f.groups.String(), f.groups.made, 0)
		if q.Having != nil {
			step("keep those having "+q.Having.String(), f.groups.kept, 0)
		}
	}
	var by []string
	for _, o := range f.q.Order {
		by = append(by, aql.PathName(o.By))
	}
	switch {
	case by != nil:
		step("sort by "+strings.Join(by, ", "), f.sorted, f.sort)
	case f.join != nil && f.groups == nil && !f.join.ordered:
		step("sort by primary keys, in the order the collections are written", f.sorted, f.sort)
	}
	if q.Offset > 0 {
		step(fmt.Sprintf("skip %d", q.Offset), f.returned, 0)
	}
	if q.Limit > 0 {
		step(fmt.Sprintf("keep %d", q.Limit), f.returned, 0)
	}
	if f.groups != nil {
		return x
	}
	for _, p := range leaves(f.fields) {
		_, p = f.sc.at(p)
		if head, _, ok := strings.Cut(p, aql.PathSep); ok {
			step("follow "+aql.Name(head)+" to fetch "+aql.PathName(p), f.returned, 0)
		}
	}
	return x
}

// ExplainChange describes how UPDATE or REMOVE would find its records.
func ExplainChange(tx *engine.Tx, branch, collection string, where aql.Expr) (*Explanation, error) {
	t, err := open(tx, branch, collection)
	if err != nil {
		return nil, err
	}
	s := &solver{tx: tx, branch: branch}
	if where, err = s.solve(where); err != nil {
		return nil, err
	}
	if err := t.prepare(where); err != nil {
		return nil, err
	}
	p, err := t.plan(where, 0)
	if err != nil {
		return nil, err
	}
	return &Explanation{Steps: append(s.steps, p.steps()...), Advice: p.advice()}, nil
}
