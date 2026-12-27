package record

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strings"
	"time"

	"github.com/sahil0017/aurex/query/aql"
)

// grouped reports whether the results are totals over groups of records.
func grouped(q aql.Find) bool {
	return q.GroupBy != nil || q.Having != nil || slices.ContainsFunc(q.Fields, aql.HasTotal) ||
		slices.ContainsFunc(q.Order, func(o aql.Order) bool { return aql.HasTotal(o.By) })
}

// groups says how to total records. Without GROUP BY there is one group, even if it is
// empty.
type groups struct {
	by     []string
	totals []string // each total that is asked for, once
	kinds  []*aql.Field

	made, kept int // when run
}

func (g *groups) String() string {
	names := func(fs []string) string {
		var out []string
		for _, f := range fs {
			out = append(out, aql.PathName(f))
		}
		return strings.Join(out, ", ")
	}
	what := "find the different values"
	if len(g.totals) > 0 {
		what = "work out " + names(g.totals)
	}
	if len(g.by) > 0 {
		what += " for each " + names(g.by)
	}
	return what
}

func newGroups(sc *scope, q aql.Find) (*groups, error) {
	g := &groups{by: q.GroupBy}
	if len(q.Fields) == 0 {
		return nil, errors.New("FIND RECORDS returns whole records; with GROUP BY or HAVING, name the fields and totals to return")
	}
	for _, f := range g.by {
		if _, err := sc.resolve(f); err != nil {
			return nil, err
		}
	}
	// resolve finds the type of a result, and notes that it is needed.
	var resolve func(name string) (*aql.Field, error)
	resolve = func(name string) (*aql.Field, error) {
		if aql.IsCalc(name) && !slices.Contains(g.by, name) {
			return typed(name, resolve)
		}
		fn, path, ok := aql.SplitAggregate(name)
		if !ok {
			f, err := sc.resolve(name)
			if err == nil && !slices.Contains(g.by, name) {
				err = fmt.Errorf("%s has many values in a group; add it to GROUP BY, or ask for a total such as MAX(%[1]s)", aql.PathName(name))
			}
			return f, err
		}
		if i := slices.Index(g.totals, name); i >= 0 {
			return g.kinds[i], nil
		}
		out := &aql.Field{Name: aql.PathName(name), Type: "INT"}
		if path != "" {
			f, err := sc.resolve(path)
			if err != nil {
				return nil, err
			}
			switch fn {
			case "SUM", "AVG":
				if f.Type != "INT" && f.Type != "FLOAT" && f.Type != "DECIMAL" {
					return nil, fmt.Errorf("%s needs a number, and %s is %s", fn, aql.PathName(path), f.Type)
				}
				if out.Type, out.Digits, out.Places = f.Type, aql.MaxDigits, f.Places; fn == "AVG" {
					out.Type = "FLOAT"
				}
			case "MIN", "MAX":
				out.Type, out.Digits, out.Places = f.Type, f.Digits, f.Places
			}
		}
		g.totals, g.kinds = append(g.totals, name), append(g.kinds, out)
		return out, nil
	}
	for _, f := range q.Fields {
		if _, err := resolve(f); err != nil {
			return nil, err
		}
	}
	for _, o := range q.Order {
		if _, err := resolve(o.By); err != nil {
			return nil, err
		}
	}
	if q.Having != nil {
		return g, prepare(q.Having, resolve)
	}
	return g, nil
}

// total is what is known of one total so far. Integers are added in 128 bits, so
// only the final sum has to fit.
type total struct {
	n    int64
	hi   int64
	lo   uint64
	f    float64
	best aql.Value
	seen map[string]struct{}
}

func (t *total) add(fn string, v aql.Value) {
	if v.V == nil {
		return
	}
	switch fn {
	case aql.CountDistinct:
		if t.seen == nil {
			t.seen = map[string]struct{}{}
		}
		k := appendExact(nil, v)
		if _, ok := t.seen[string(k)]; ok {
			return
		}
		t.seen[string(k)] = struct{}{}
	case "SUM", "AVG":
		switch x := v.V.(type) {
		case int64:
			t.sum(x)
		case aql.Decimal:
			t.sum(x.Units)
		case float64:
			t.f += x
		}
	case "MIN":
		if t.n == 0 || less(v, t.best) {
			t.best = v
		}
	case "MAX":
		if t.n == 0 || less(t.best, v) {
			t.best = v
		}
	}
	t.n++
}

func (t *total) sum(x int64) {
	var carry uint64
	t.lo, carry = bits.Add64(t.lo, uint64(x), 0)
	t.hi += x>>63 + int64(carry)
}

// result finishes the total. Apart from counts, a total of nothing is missing.
func (t *total) result(fn string, kind *aql.Field, whole bool) (aql.Value, error) {
	if strings.HasPrefix(fn, "COUNT") {
		return aql.Value{V: t.n}, nil
	}
	if t.n == 0 {
		return aql.Value{}, nil
	}
	switch fn {
	case "MIN", "MAX":
		return t.best, nil
	case "SUM":
		if whole {
			if t.hi != int64(t.lo)>>63 {
				return aql.Value{}, fmt.Errorf("%s is too large for %s", kind.Name, kind.Type)
			}
			if kind.Type == "DECIMAL" {
				return aql.Value{V: aql.Decimal{Units: int64(t.lo), Places: kind.Places}}, nil
			}
			return aql.Value{V: int64(t.lo)}, nil
		}
	}
	f := t.f
	if whole {
		hi, lo, sign := t.hi, t.lo, 1.0
		if hi < 0 { // work with the size, as subtracting large numbers loses digits
			var borrow uint64
			lo, borrow = bits.Sub64(0, lo, 0)
			hi, sign = -hi-int64(borrow), -1
		}
		f = sign * (math.Ldexp(float64(hi), 64) + float64(lo))
	}
	if fn == "AVG" {
		f /= float64(t.n) * float64(pow10(kind.Places)) // which is 0 for other types
	}
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return aql.Value{}, fmt.Errorf("%s is too large for FLOAT", kind.Name)
	}
	return aql.Value{V: f}, nil
}

// appendExact is appendIndexed without cutting long text, so different values never
// look the same.
func appendExact(b []byte, v aql.Value) []byte {
	if s, ok := v.V.(string); ok {
		return append(append(append(b, 1), s...), 0)
	}
	return appendIndexed(b, v)
}

func (f *find) runGroups() ([][]any, error) {
	type group struct {
		order  string // sorts as the values of by do
		by     Row
		totals []total
		done   Row
	}
	g, t, sc := f.groups, f.t, f.sc
	by := make([]col, len(g.by))
	fns, of := make([]string, len(g.totals)), make([]col, len(g.totals))
	whole := make([]bool, len(g.totals)) // the values are integers
	for i, name := range g.by {
		var err error
		if by[i], err = sc.col(name); err != nil {
			return nil, err
		}
	}
	for i, name := range g.totals {
		fn, p, _ := aql.SplitAggregate(name)
		if fns[i] = fn; p == "" {
			continue
		}
		var err error
		if of[i], err = sc.col(p); err != nil {
			return nil, err
		}
		k, err := sc.resolve(p)
		if err != nil {
			return nil, err
		}
		whole[i] = k.Type == "INT" || k.Type == "DECIMAL"
	}
	// The record being added: its stored form, or one of each source.
	var b []byte
	var rs []Row
	read := func(c col) (aql.Value, error) {
		if rs != nil {
			return c.of(rs)
		}
		if c.calc != nil {
			return c.stored(b)
		}
		v, err := t.value(b, c.at)
		if err == nil && c.next != nil {
			v, err = c.follow(v)
		}
		return v, err
	}
	// number reads an INT, or the units of a DECIMAL, of the record itself, without
	// making a Value.
	number := func(p col) (n int64, there bool, err error) {
		at := t.find(b, p.at)
		if at == 0 {
			return 0, false, nil
		}
		if at > 0 {
			if n, ok := intAt(b, at); ok {
				return n, true, nil
			}
		}
		return 0, false, t.corrupt(errRow)
	}
	plain := func(p col) bool {
		return f.join == nil && p.path != nil && p.next == nil && (t.kinds[p.at] == kInt || t.kinds[p.at] >= kDecimal)
	}
	byNumber, sums := make([]bool, len(by)), make([]bool, len(fns))
	for i, p := range by {
		byNumber[i] = plain(p)
	}
	for i, p := range of {
		sums[i] = plain(p) && (fns[i] == "SUM" || fns[i] == "AVG")
	}
	all := map[string]*group{}
	var only *group
	if len(by) == 0 {
		only = &group{totals: make([]total, len(fns))}
		all[""] = only
	}
	var space []byte
	find := func() (*group, error) {
		if only != nil {
			return only, nil
		}
		space = space[:0]
		for i, p := range by {
			if byNumber[i] {
				n, there, err := number(p)
				if err != nil {
					return nil, err
				}
				if there {
					space = appendIndexedInt(space, n)
				} else {
					space = appendIndexed(space, aql.Value{})
				}
				continue
			}
			v, err := read(p)
			if err != nil {
				return nil, err
			}
			space = appendExact(space, v)
		}
		x := all[string(space)]
		if x == nil {
			x = &group{order: string(space), by: make(Row, len(by)), totals: make([]total, len(fns))}
			for i, p := range by {
				var err error
				if x.by[i], err = read(p); err != nil {
					return nil, err
				}
			}
			all[x.order] = x
		}
		return x, nil
	}
	add := func() error {
		x, err := find()
		if err != nil {
			return err
		}
		for i, p := range of {
			if p.path == nil && p.calc == nil {
				x.totals[i].n++
				continue
			}
			if sums[i] {
				n, there, err := number(p)
				if err != nil {
					return err
				}
				if there {
					x.totals[i].sum(n)
					x.totals[i].n++
				}
				continue
			}
			v, err := read(p)
			if err != nil {
				return err
			}
			x.totals[i].add(fns[i], v)
		}
		return nil
	}
	var err error
	switch {
	case f.join == nil:
		err = f.plan.run(func(record []byte) error { b = record; return add() })
	case f.join.ordered || f.unordered:
		err = f.join.run(func(now []Row) error { rs = now; return add() })
	default:
		var kept [][]Row
		if err = f.join.run(func(now []Row) error { kept = append(kept, slices.Clone(now)); return nil }); err == nil {
			slices.SortFunc(kept, f.join.before)
			for _, rs = range kept {
				if err = add(); err != nil {
					break
				}
			}
		}
	}
	if err != nil {
		return nil, err
	}
	// The results of a group: its values, its totals, and calculations on those.
	made := map[string]reader[*group]{}
	kind := func(name string) (*aql.Field, error) {
		if i := slices.Index(g.totals, name); i >= 0 {
			return g.kinds[i], nil
		}
		return sc.resolve(name)
	}
	var result func(name string) (reader[*group], error)
	result = func(name string) (reader[*group], error) {
		if i := slices.Index(g.by, name); i >= 0 {
			return func(x *group) (aql.Value, error) { return x.by[i], nil }, nil
		}
		if i := slices.Index(g.totals, name); i >= 0 {
			return func(x *group) (aql.Value, error) { return x.done[i], nil }, nil
		}
		return calculate(name, kind, result)
	}
	var failed error
	get := func(x *group, name string) aql.Value {
		read := made[name]
		if read == nil {
			if read, err = result(name); err != nil {
				failed = err
				return aql.Value{}
			}
			made[name] = read
		}
		v, err := read(x)
		if err != nil {
			failed = err
		}
		return v
	}
	out := make([]*group, 0, len(all))
	for _, x := range all {
		x.done = make(Row, len(fns))
		for i := range fns {
			if x.done[i], err = x.totals[i].result(fns[i], g.kinds[i], whole[i]); err != nil {
				return nil, err
			}
		}
		if f.q.Having == nil || f.q.Having.Eval(func(name string) aql.Value { return get(x, name) }) == aql.True {
			out = append(out, x)
		}
	}
	g.made, g.kept = len(all), len(out)
	start := time.Now()
	slices.SortFunc(out, func(a, b *group) int {
		for _, o := range f.q.Order {
			if c := order(get(a, o.By), get(b, o.By)); c != 0 {
				if o.Desc {
					return -c
				}
				return c
			}
		}
		return strings.Compare(a.order, b.order)
	})
	f.sorted, f.sort = len(out), time.Since(start)
	out = out[min(f.q.Offset, len(out)):]
	if f.q.Limit > 0 && len(out) > f.q.Limit {
		out = out[:f.q.Limit]
	}
	f.returned = len(out)
	var rows [][]any
	for _, x := range out {
		row := make([]any, len(f.fields))
		for i, name := range f.fields {
			row[i] = get(x, name).V
		}
		rows = append(rows, row)
	}
	return rows, failed
}
