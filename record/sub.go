package record

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// solver runs the queries within a condition, which do not depend on the records it is
// checked on, and puts what they find in their place.
type solver struct {
	tx     *engine.Tx
	branch string
	steps  []Step
}

// solve returns a condition without queries in it. The one given is not changed, since a
// statement can be run again.
func (s *solver) solve(e aql.Expr) (aql.Expr, error) {
	pair := func(l, r aql.Expr) (aql.Expr, aql.Expr, error) {
		l, err := s.solve(l)
		if err == nil {
			r, err = s.solve(r)
		}
		return l, r, err
	}
	var err error
	switch e := e.(type) {
	case aql.And:
		e.L, e.R, err = pair(e.L, e.R)
		return e, err
	case aql.Or:
		e.L, e.R, err = pair(e.L, e.R)
		return e, err
	case aql.Not:
		e.X, err = s.solve(e.X)
		return e, err
	case *aql.Comparison:
		if e.Sub != nil {
			return s.run(*e)
		}
	}
	return e, nil
}

func (s *solver) run(c aql.Comparison) (aql.Expr, error) {
	start := time.Now()
	names, rows, err := Find(s.tx, s.branch, *c.Sub)
	if err != nil {
		return nil, fmt.Errorf("in the query for %s: %w (it is run by itself, so it cannot use fields of the query around it)", aql.PathName(c.Field), err)
	}
	if len(names) != 1 {
		return nil, fmt.Errorf("the query for %s must return one field, not %d", aql.PathName(c.Field), len(names))
	}
	s.steps = append(s.steps, Step{What: "run the query in parentheses for " + aql.PathName(c.Field), Estimate: -1, Actual: len(rows), Time: time.Since(start)})
	c.Sub = nil
	if c.Op != "IN" {
		if len(rows) > 1 {
			return nil, fmt.Errorf("the query for %s found %d values where one is needed; use IN, a total or LIMIT 1", aql.PathName(c.Field), len(rows))
		}
		if len(rows) == 1 && rows[0][0] != nil {
			c.Value, c.Found = aql.Value{V: rows[0][0]}, true
		} else {
			c.List = &aql.List{None: true} // comparing with a missing value is never true
		}
		return &c, nil
	}
	c.List = &aql.List{}
	for _, r := range rows {
		if r[0] == nil {
			c.List.None = true
		} else {
			c.List.Values = append(c.List.Values, aql.Value{V: r[0]})
		}
	}
	if len(c.List.Values) == 1 && !c.List.None { // which an index can find
		c.Op, c.Value, c.Found, c.List = "=", c.List.Values[0], true, nil
	}
	return &c, nil
}

// all solves the conditions of a query, which becomes a copy where they change.
func (s *solver) all(q *aql.Find) (err error) {
	if q.Where, err = s.solve(q.Where); err != nil {
		return err
	}
	if q.Having, err = s.solve(q.Having); err != nil {
		return err
	}
	q.Joins = slices.Clone(q.Joins)
	for i := range q.Joins {
		if q.Joins[i].On, err = s.solve(q.Joins[i].On); err != nil {
			return err
		}
	}
	return nil
}

// suit converts a value to compare with a field.
func suit(f *aql.Field, v aql.Value, found bool) (aql.Value, error) {
	switch x := v.V.(type) {
	case float64:
		if f.Type == "INT" {
			return v, nil // comparing an integer field with 1.5 is meaningful
		}
		if d, ok := aql.Near(x); ok && found && f.Type == "DECIMAL" {
			v.V = d // the average of a DECIMAL is a FLOAT
		}
	case aql.Decimal:
		if f.Type == "FLOAT" {
			return aql.Value{V: x.Float()}, nil
		}
		if f.Type == "INT" {
			if d, ok := x.To(0); ok {
				v.V = d.Units
			}
			return v, nil
		}
	}
	if f.Type != "DECIMAL" {
		return coerce(f, v)
	}
	d, err := aql.ToDecimal(v) // as is comparing with more places, or a larger number
	if err != nil {
		return v, fmt.Errorf("field %s is %s: %w", aql.Name(f.Name), f.TypeName(), err)
	}
	if same, ok := d.To(f.Places); ok {
		d = same
	}
	return aql.Value{V: d}, nil
}

// suitList converts the values of IN, and puts them in order.
func suitList(f *aql.Field, l *aql.List) error {
	for i, v := range l.Values {
		var err error
		if l.Values[i], err = suit(f, v, true); err != nil {
			return err
		}
	}
	slices.SortFunc(l.Values, func(a, b aql.Value) int { c, _ := aql.Compare(a, b); return c })
	l.Values = slices.CompactFunc(l.Values, aql.Equal)
	return nil
}

// union is several queries whose results are put together.
type union struct {
	q     aql.Find // the order and limits of the whole
	parts []*find
	kinds []*aql.Field // of the results
	names []string
	took  []time.Duration
	found []int
	made  int
	sort  time.Duration
}

func newUnion(tx *engine.Tx, branch string, q aql.Find) (*union, error) {
	u := &union{q: q, names: nil}
	first := q
	first.Union, first.Order, first.Limit, first.Offset = nil, nil, 0, 0
	all := []aql.Find{first}
	for _, x := range q.Union {
		all = append(all, x.Find)
	}
	for i, x := range all {
		f, err := newFind(tx, branch, x)
		if err != nil {
			return nil, err
		}
		kinds, err := f.kinds()
		if err != nil {
			return nil, err
		}
		u.parts = append(u.parts, f)
		if i == 0 {
			u.names, u.kinds = f.names, kinds
			continue
		}
		if len(kinds) != len(u.kinds) {
			return nil, fmt.Errorf("the queries joined by UNION return %d and %d fields; they must return as many", len(u.kinds), len(kinds))
		}
		for j, k := range kinds {
			if u.kinds[j], err = both(u.kinds[j], k); err != nil {
				return nil, fmt.Errorf("result %d of the queries joined by UNION: %w", j+1, err)
			}
		}
	}
	u.q.Order = slices.Clone(q.Order)
	for i := range u.q.Order {
		o := &u.q.Order[i]
		if o.At == 0 {
			o.At = slices.Index(u.names, o.By) + 1
			if o.At > 0 && slices.Contains(u.names[o.At:], o.By) {
				return nil, fmt.Errorf("two results are called %s; sort by position", aql.Name(o.By))
			}
		}
		if o.At < 1 || o.At > len(u.names) {
			what := aql.Name(o.By)
			if o.By == "" {
				what = "at position " + fmt.Sprint(o.At)
			}
			return nil, fmt.Errorf("there is no result %s to sort by; after UNION, use the names of the first query's results: %s", what, strings.Join(u.names, ", "))
		}
	}
	return u, nil
}

// both is the type that can hold the values of two.
func both(a, b *aql.Field) (*aql.Field, error) {
	number := func(f *aql.Field) bool { return f.Type == "INT" || f.Type == "FLOAT" || f.Type == "DECIMAL" }
	out := *a
	switch {
	case a.Type == b.Type:
		out.Places = max(a.Places, b.Places)
	case !number(a) || !number(b):
		return nil, fmt.Errorf("one is %s and the other %s", a.Type, b.Type)
	case a.Type == "FLOAT" || b.Type == "FLOAT":
		out.Type, out.Places = "FLOAT", 0
	default:
		out.Type, out.Places = "DECIMAL", max(a.Places, b.Places)
	}
	return &out, nil
}

// kinds finds the types of the results.
func (f *find) kinds() (out []*aql.Field, err error) {
	resolve := f.sc.resolve
	if f.groups != nil {
		resolve = func(name string) (*aql.Field, error) {
			if i := slices.Index(f.groups.totals, name); i >= 0 {
				return f.groups.kinds[i], nil
			}
			return f.sc.resolve(name)
		}
	}
	for _, name := range f.fields {
		k, err := typed(name, resolve)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, nil
}

func (u *union) run() ([][]any, error) {
	var out [][]any
	seen := map[string]struct{}{}
	seenTo := 0 // how many of out are in seen, and all different
	u.took, u.found = nil, nil
	key := func(r []any) string {
		var b []byte
		for _, v := range r {
			b = appendExact(b, aql.Value{V: v})
		}
		return string(b)
	}
	for i, f := range u.parts {
		start := time.Now()
		rows, err := f.run()
		if err != nil {
			return nil, err
		}
		u.took, u.found = append(u.took, time.Since(start)), append(u.found, len(rows))
		for _, r := range rows {
			for j, k := range u.kinds {
				if r[j], err = convert(k, r[j]); err != nil {
					return nil, err
				}
			}
		}
		out = append(out, rows...)
		if i == 0 || u.q.Union[i-1].All {
			continue
		}
		if seenTo == 0 { // UNION leaves out repeats in all before it too
			clear(seen)
		}
		kept := out[:seenTo]
		for _, r := range out[seenTo:] {
			k := key(r)
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				kept = append(kept, r)
			}
		}
		clear(out[len(kept):])
		out = kept
		seenTo = len(out)
	}
	u.made = len(out)
	start := time.Now()
	if u.q.Order != nil {
		slices.SortStableFunc(out, func(a, b []any) int {
			for _, o := range u.q.Order {
				if c := order(aql.Value{V: a[o.At-1]}, aql.Value{V: b[o.At-1]}); c != 0 {
					if o.Desc {
						return -c
					}
					return c
				}
			}
			return 0
		})
	}
	u.sort = time.Since(start)
	out = out[min(u.q.Offset, len(out)):]
	if u.q.Limit > 0 && len(out) > u.q.Limit {
		out = out[:u.q.Limit]
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// convert writes a value of one of the queries as the type of the whole.
func convert(k *aql.Field, v any) (any, error) {
	switch x := v.(type) {
	case int64:
		if k.Type == "FLOAT" {
			return float64(x), nil
		}
		if k.Type != "DECIMAL" {
			return v, nil
		}
		v = aql.Decimal{Units: x}
	case aql.Decimal:
		if k.Type == "FLOAT" {
			return x.Float(), nil
		}
	default:
		return v, nil
	}
	d, ok := v.(aql.Decimal).To(k.Places)
	if !ok {
		return nil, fmt.Errorf("%s does not fit with %d digits after the point, as the other query's results have", v, k.Places)
	}
	return d, nil
}

func (u *union) explain(analyze bool) (*Explanation, error) {
	if analyze {
		if _, err := u.run(); err != nil {
			return nil, err
		}
	}
	x := &Explanation{Ran: analyze}
	step := func(what string, actual int, took time.Duration) {
		x.Steps = append(x.Steps, Step{What: what, Estimate: -1, Actual: actual, Time: took})
	}
	for i, f := range u.parts {
		one := f.explain(analyze)
		x.Steps = append(x.Steps, one.Steps...)
		if x.Advice == "" {
			x.Advice = one.Advice
		}
		if i == 0 {
			continue
		}
		n := 0
		if analyze {
			n = u.found[i]
		}
		what := "add those to the results before"
		if !u.q.Union[i-1].All {
			what += ", leaving out repeats"
		}
		step(what, n, 0)
	}
	if u.q.Order != nil {
		var by []string
		for _, o := range u.q.Order {
			by = append(by, aql.Name(u.names[o.At-1]))
		}
		step("sort by "+strings.Join(by, ", "), u.made, u.sort)
	}
	left := max(0, u.made-u.q.Offset)
	if u.q.Offset > 0 {
		step(fmt.Sprintf("skip %d", u.q.Offset), left, 0)
	}
	if u.q.Limit > 0 {
		step(fmt.Sprintf("keep %d", u.q.Limit), min(left, u.q.Limit), 0)
	}
	return x, nil
}
