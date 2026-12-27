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
	total := func(f string) bool { _, _, ok := aql.SplitAggregate(f); return ok }
	return q.GroupBy != nil || q.Having != nil || total(q.OrderBy) || slices.ContainsFunc(q.Fields, total)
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

func newGroups(t *table, q aql.Find) (*groups, error) {
	g := &groups{by: q.GroupBy}
	if len(q.Fields) == 0 {
		return nil, errors.New("FIND RECORDS returns whole records; with GROUP BY or HAVING, name the fields and totals to return")
	}
	for _, f := range g.by {
		if _, err := t.resolve(f); err != nil {
			return nil, err
		}
	}
	// resolve finds the type of a result, and notes that it is needed.
	resolve := func(name string) (*aql.Field, error) {
		fn, path, ok := aql.SplitAggregate(name)
		if !ok {
			f, err := t.resolve(name)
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
			f, err := t.resolve(path)
			if err != nil {
				return nil, err
			}
			switch fn {
			case "SUM", "AVG":
				if f.Type != "INT" && f.Type != "FLOAT" {
					return nil, fmt.Errorf("%s needs a number, and %s is %s", fn, aql.PathName(path), f.Type)
				}
				if out.Type = f.Type; fn == "AVG" {
					out.Type = "FLOAT"
				}
			case "MIN", "MAX":
				out.Type = f.Type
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
	if q.OrderBy != "" {
		if _, err := resolve(q.OrderBy); err != nil {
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
				return aql.Value{}, fmt.Errorf("%s is too large for INT", kind.Name)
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
		f /= float64(t.n)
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
	g, t, look := f.groups, f.t, f.plan.look
	by := make([]*path, len(g.by))
	fns, of := make([]string, len(g.totals)), make([]*path, len(g.totals))
	whole := make([]bool, len(g.totals)) // the values are integers
	for i, name := range g.by {
		var err error
		if by[i], err = look.path(name); err != nil {
			return nil, err
		}
	}
	for i, name := range g.totals {
		fn, p, _ := aql.SplitAggregate(name)
		if fns[i] = fn; p == "" {
			continue
		}
		var err error
		if of[i], err = look.path(p); err != nil {
			return nil, err
		}
		k, err := t.resolve(p)
		if err != nil {
			return nil, err
		}
		whole[i] = k.Type == "INT"
	}
	read := func(p *path, b []byte) (aql.Value, error) {
		v, err := t.value(b, p.at)
		if err == nil && p.next != nil {
			v, err = p.follow(v)
		}
		return v, err
	}
	// number reads an integer of the record itself, without making a Value.
	number := func(p *path, b []byte) (n int64, there bool, err error) {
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
	plain := func(p *path) bool { return p != nil && p.next == nil && t.kinds[p.at] == kInt }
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
	find := func(b []byte) (*group, error) {
		if only != nil {
			return only, nil
		}
		space = space[:0]
		for i, p := range by {
			if byNumber[i] {
				n, there, err := number(p, b)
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
			v, err := read(p, b)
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
				if x.by[i], err = read(p, b); err != nil {
					return nil, err
				}
			}
			all[x.order] = x
		}
		return x, nil
	}
	err := f.plan.run(func(b []byte) error {
		x, err := find(b)
		if err != nil {
			return err
		}
		for i, p := range of {
			if p == nil {
				x.totals[i].n++
				continue
			}
			if sums[i] {
				n, there, err := number(p, b)
				if err != nil {
					return err
				}
				if there {
					x.totals[i].sum(n)
					x.totals[i].n++
				}
				continue
			}
			v, err := read(p, b)
			if err != nil {
				return err
			}
			x.totals[i].add(fns[i], v)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	get := func(x *group, name string) aql.Value {
		if i := slices.Index(g.totals, name); i >= 0 {
			return x.done[i]
		}
		return x.by[slices.Index(g.by, name)]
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
		if f.q.OrderBy != "" {
			x, y := get(a, f.q.OrderBy), get(b, f.q.OrderBy)
			if f.q.Desc {
				x, y = y, x
			}
			if less(x, y) {
				return -1
			}
			if less(y, x) {
				return 1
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
	return rows, nil
}
