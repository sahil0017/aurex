package record

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// This runs an aql.Query, which can say more than an aql.Find. A query is first prepared:
// names are looked up, types are checked, and conditions go down to the sources they are
// about. Collections are read with Find, which chooses an index. What comes back is then
// worked on in memory.

// Env is what a Query runs in.
type Env struct {
	Tx     *engine.Tx
	Branch string
	Now    time.Time
	// Table opens a built-in table, or what a statement such as RECALL finds. ok is false
	// if there is none of that name.
	Table func(name string, finds aql.Statement) (t Table, ok bool, err error)

	steps   *[]Step
	analyze bool
	views   int // how deep in views this is
	firing  *firing
	// recursing is set within the part of a recursive query that is run again and again, in
	// which nothing found may be kept.
	recursing bool
}

// Table is a source of rows other than a collection.
type Table struct {
	Name  string
	Names []string
	Kinds []string // types, or empty where values differ in type
	Rows  func() ([][]any, error)
}

const (
	anyKind  = ""     // values of different types
	nullKind = "NULL" // only missing values
)

const mostRows = 5_000_000 // in memory at once, for one part of a query

var errRows = fmt.Errorf("a part of the query has more than %d rows; add conditions", mostRows)

// value is an expression ready to be calculated on a row, in a frame.
type value func(f *frame) (any, error)

// frame is a row, with those of the queries around it.
type frame struct {
	row []any
	up  *frame
}

// expr is a prepared expression.
type expr struct {
	get  value
	kind *aql.Field
	lit  bool // it is always the same
}

// column is a field of a source.
type column struct {
	name string
	kind *aql.Field
	at   int  // in the row
	used bool // it is needed
	twin bool // USING has made it the same as another, which its name alone means
	path string
}

// input is a prepared source: what a leaf of FROM reads.
type input struct {
	name  string
	cols  []*column
	t     *table                           // if it is a collection
	run   func(up *frame) ([][]any, error) // if not
	what  string
	push  []pushed // conditions that Find can check
	keep  []expr   // conditions on this alone
	texts []string
	index int

	rows  [][]any            // if it is read again for each row of a query around it
	runs  int                // how often it was looked through for equal values
	table map[string][][]any // by those values
}

// pushed is a condition whose value is known before reading.
type pushed struct {
	field, op string
	with      expr
}

// scope is what names mean in one SELECT.
type scope2 struct {
	env    *Env
	up     *scope2
	inputs []*input
	ctes   map[string]*cte
	// outer lists the columns of queries around this one that it uses.
	outer *[]use
	// special, if set, reads expressions that stand for something already worked out, such
	// as totals. If it is final, fields can be used only so.
	special func(n aql.Node) (*expr, error)
	final   bool
	uses    map[*input]bool // since last cleared
	quiet   bool            // only finding out which sources are used
	outputs []output        // names that ORDER BY can use, before fields
	where   string          // where totals cannot stand
}

type output struct {
	name string
	expr
}

// use reads a column of a query around this one.
type use struct{ get value }

type cte struct {
	name  string
	names []string
	kinds []*aql.Field
	run   func() ([][]any, error)
	rows  [][]any
	ready bool
	self  bool // it is being defined, and rows are those of the last round
}

// prepared is a query ready to run.
type prepared struct {
	names []string
	kinds []*aql.Field
	run   func(up *frame) ([][]any, error)
	outer []use // of the queries around it
}

func kindNamed(t string) *aql.Field { return &aql.Field{Type: t} }

func isNumber(k *aql.Field) bool { return k.Type == "INT" || k.Type == "FLOAT" || k.Type == "DECIMAL" }

func loose(k *aql.Field) bool { return k.Type == anyKind || k.Type == nullKind }

// unify is the type that can hold values of two.
func unify(a, b *aql.Field) (*aql.Field, error) {
	switch {
	case a.Type == nullKind:
		return b, nil
	case b.Type == nullKind:
		return a, nil
	case a.Type == anyKind || b.Type == anyKind:
		return kindNamed(anyKind), nil
	}
	return both(a, b)
}

func to(k *aql.Field, v any) (any, error) {
	if v == nil || !isNumber(k) {
		return v, nil
	}
	if d, ok := v.(aql.Decimal); ok && d.Places == k.Places && k.Type == "DECIMAL" {
		return v, nil
	}
	return convert(k, v)
}

// RunQuery returns the names of the results and the rows.
func RunQuery(env Env, q *aql.Query) ([]string, [][]any, error) {
	p, err := env.prepare(q, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	rows, err := p.run(nil)
	return p.names, rows, err
}

// ExplainQuery describes the parts of a query in the order they are done. Without analyze,
// it runs nothing.
func ExplainQuery(env Env, q *aql.Query, analyze bool) (*Explanation, error) {
	x := &Explanation{Ran: analyze}
	env.steps, env.analyze = &x.Steps, analyze
	most, tell := 0, env.Tx.Wasted
	env.Tx.Wasted = func(index string, read, kept int) {
		if read-kept > most {
			x.Advice, most = index, read-kept
		}
		if tell != nil {
			tell(index, read, kept)
		}
	}
	defer func() { env.Tx.Wasted = tell }()
	p, err := env.prepare(q, nil, nil)
	if err == nil && analyze {
		x.Steps = nil
		_, err = p.run(nil)
	}
	if err != nil {
		return nil, err
	}
	if len(x.Steps) > 60 {
		n := len(x.Steps) - 60
		x.Steps = append(x.Steps[:60], Step{What: fmt.Sprintf("and %d more", n), Estimate: -1})
	}
	return x, nil
}

// plan notes a step when it is prepared, and done when it has run.
func (env *Env) plan(format string, a ...any) {
	if env.steps != nil && !env.analyze {
		*env.steps = append(*env.steps, Step{What: fmt.Sprintf(format, a...), Estimate: -1})
	}
}

func (env *Env) done(rows int, start time.Time, format string, a ...any) {
	if env.steps != nil && env.analyze {
		*env.steps = append(*env.steps, Step{What: fmt.Sprintf(format, a...), Estimate: -1, Actual: rows, Time: time.Since(start)})
	}
}

func (env *Env) stopped() error {
	select {
	case <-env.Tx.Stop:
		return engine.ErrStopped
	default:
		return nil
	}
}

// prepare makes a query ready. up is the query around it, if it can use its fields.
func (env *Env) prepare(q *aql.Query, up *scope2, ctes map[string]*cte) (*prepared, error) {
	if q.With != nil {
		ctes = maps.Clone(ctes)
		if ctes == nil {
			ctes = map[string]*cte{}
		}
		for _, w := range q.With {
			c, err := env.with(w, q.Recursive, ctes)
			if err != nil {
				return nil, fmt.Errorf("in %s: %w", aql.Name(w.Name), err)
			}
			ctes[w.Name] = c
		}
	}
	var p *prepared
	var err error
	switch {
	case q.Select != nil:
		return env.selects(q, up, ctes)
	case q.Op == "":
		if p, err = env.prepare(q.L, up, ctes); err != nil {
			return nil, err
		}
	default:
		if p, err = env.sets(q, up, ctes); err != nil {
			return nil, err
		}
	}
	if q.Order == nil && q.Limit == nil && q.Offset == 0 {
		return p, nil
	}
	sc := &scope2{env: env, up: nil, outer: &p.outer, final: true, where: "ORDER BY"}
	for i, n := range p.names {
		sc.outputs = append(sc.outputs, output{n, expr{get: func(f *frame) (any, error) { return f.row[i], nil }, kind: p.kinds[i]}})
	}
	by, err := sc.sorts(q.Order)
	if err != nil {
		return nil, err
	}
	run := p.run
	out := *p
	out.run = func(up *frame) ([][]any, error) {
		rows, err := run(up)
		if err != nil {
			return nil, err
		}
		if by != nil {
			if rows, err = env.sort(rows, rows, by, up); err != nil {
				return nil, err
			}
		}
		return cut(rows, q), nil
	}
	return &out, nil
}

func cut[T any](rows []T, q *aql.Query) []T {
	rows = rows[min(q.Offset, len(rows)):]
	if q.Limit != nil && len(rows) > *q.Limit {
		rows = rows[:*q.Limit]
	}
	return rows
}

func rowKey(b []byte, r []any) []byte {
	for _, v := range r {
		b = appendSame(b, v)
	}
	return b
}

// appendSame writes a value so that two are written alike exactly when they are equal,
// whatever types of number they are.
func appendSame(b []byte, v any) []byte {
	switch x := v.(type) {
	case float64:
		if x == float64(int64(x)) && x < 1e15 && x > -1e15 {
			v = int64(x)
		} else if d, ok := aql.Near(x); ok {
			v = d
		}
	}
	if d, ok := v.(aql.Decimal); ok {
		if d = d.Shortest(); d.Places == 0 {
			v = d.Units
		} else {
			return append(append(append(b, 9), d.String()...), 0)
		}
	}
	return appendExact(b, aql.Value{V: v})
}

func (env *Env) sets(q *aql.Query, up *scope2, ctes map[string]*cte) (*prepared, error) {
	l, err := env.prepare(q.L, up, ctes)
	if err != nil {
		return nil, err
	}
	r, err := env.prepare(q.R, up, ctes)
	if err != nil {
		return nil, err
	}
	if len(l.kinds) != len(r.kinds) {
		return nil, fmt.Errorf("the queries joined by %s return %d and %d fields; they must return as many", q.Op, len(l.kinds), len(r.kinds))
	}
	out := &prepared{names: l.names, outer: append(slices.Clone(l.outer), r.outer...)}
	for i := range l.kinds {
		k, err := unify(l.kinds[i], r.kinds[i])
		if err != nil {
			return nil, fmt.Errorf("result %d of the queries joined by %s: %w", i+1, q.Op, err)
		}
		out.kinds = append(out.kinds, k)
	}
	env.plan("%s of the two", strings.ToLower(q.Op))
	read := func(p *prepared, up *frame) ([][]any, error) {
		rows, err := p.run(up)
		if err != nil {
			return nil, err
		}
		for i, k := range out.kinds {
			if !isNumber(k) || *p.kinds[i] == *k {
				continue
			}
			for j := range rows {
				if j == 0 {
					rows = slices.Clone(rows)
				}
				r := slices.Clone(rows[j])
				if r[i], err = to(k, r[i]); err != nil {
					return nil, err
				}
				rows[j] = r
			}
		}
		return rows, nil
	}
	out.run = func(up *frame) ([][]any, error) {
		a, err := read(l, up)
		if err != nil {
			return nil, err
		}
		b, err := read(r, up)
		if err != nil {
			return nil, err
		}
		start := time.Now()
		rows := combine(q.Op, q.All, a, b)
		env.done(len(rows), start, "%s of the two", strings.ToLower(q.Op))
		return rows, nil
	}
	return out, nil
}

func combine(op string, all bool, a, b [][]any) [][]any {
	if op == "UNION" && all {
		return append(a[:len(a):len(a)], b...)
	}
	var out [][]any
	var space []byte
	key := func(r []any) string { space = rowKey(space[:0], r); return string(space) }
	seen := map[string]int{}
	if op == "UNION" {
		for _, rows := range [][][]any{a, b} {
			for _, r := range rows {
				if k := key(r); seen[k] == 0 {
					seen[k] = 1
					out = append(out, r)
				}
			}
		}
		return out
	}
	for _, r := range b {
		seen[key(r)]++
	}
	given := map[string]bool{}
	for _, r := range a {
		k := key(r)
		in := seen[k] > 0
		if all {
			if in {
				seen[k]--
			}
		} else if given[k] {
			continue
		}
		if in == (op == "INTERSECT") {
			given[k] = true
			out = append(out, r)
		}
	}
	return out
}

// with prepares a query named by WITH.
func (env *Env) with(w aql.With, recursive bool, ctes map[string]*cte) (*cte, error) {
	c := &cte{name: w.Name}
	rename := func(names []string) error {
		if w.Columns == nil {
			c.names = names
			return nil
		}
		if c.names = w.Columns; len(w.Columns) != len(names) {
			return fmt.Errorf("%d names are given for %d results", len(w.Columns), len(names))
		}
		return nil
	}
	q := w.Query
	if !recursive || q.Op != "UNION" || !reads(q.R, w.Name) {
		p, err := env.prepare(q, nil, ctes)
		if err != nil {
			return nil, err
		}
		c.kinds = p.kinds
		c.run = func() ([][]any, error) { return p.run(nil) }
		return c, rename(p.names)
	}
	if q.Order != nil || q.Limit != nil || q.Offset != 0 {
		return nil, errors.New("ORDER BY and LIMIT go in the query that uses this one")
	}
	first, err := env.prepare(q.L, nil, ctes)
	if err != nil {
		return nil, err
	}
	if err := rename(first.names); err != nil {
		return nil, err
	}
	c.kinds, c.self = first.kinds, true
	inner := maps.Clone(ctes)
	inner[w.Name] = c
	again := *env
	again.recursing = true
	next, err := again.prepare(q.R, nil, inner)
	if err != nil {
		return nil, err
	}
	if len(next.kinds) != len(first.kinds) {
		return nil, fmt.Errorf("its two queries return %d and %d fields", len(first.kinds), len(next.kinds))
	}
	for i, k := range next.kinds {
		if u, err := unify(c.kinds[i], k); err != nil {
			return nil, fmt.Errorf("result %d: %w", i+1, err)
		} else if u.Type != c.kinds[i].Type && c.kinds[i].Type != nullKind {
			return nil, fmt.Errorf("result %d is %s at first and %s afterwards; use CAST", i+1, c.kinds[i].Type, k.Type)
		}
	}
	out := *c // what others read
	out.self = false
	out.run = func() ([][]any, error) {
		now, err := first.run(nil)
		if err != nil {
			return nil, err
		}
		var all [][]any
		seen := map[string]bool{}
		for round := 0; len(now) > 0; round++ {
			var fresh [][]any
			for _, r := range now {
				r = slices.Clone(r)
				for i, k := range c.kinds {
					if r[i], err = to(k, r[i]); err != nil {
						return nil, err
					}
				}
				if !q.All {
					k := string(rowKey(nil, r))
					if seen[k] {
						continue
					}
					seen[k] = true
				}
				fresh = append(fresh, r)
			}
			all = append(all, fresh...)
			if len(all) > mostRows || round > 1_000_000 {
				return nil, fmt.Errorf("%s does not seem to end", aql.Name(w.Name))
			}
			if err := env.stopped(); err != nil {
				return nil, err
			}
			c.rows = fresh
			if len(fresh) == 0 {
				break
			}
			if now, err = next.run(nil); err != nil {
				return nil, err
			}
		}
		return all, nil
	}
	return &out, nil
}

// reads reports whether a query reads a source of a name.
func reads(q *aql.Query, name string) bool {
	if q == nil {
		return false
	}
	var from func(s *aql.Source) bool
	from = func(s *aql.Source) bool {
		return s != nil && (s.Name == name || reads(s.Query, name) || from(s.L) || from(s.R))
	}
	return reads(q.L, name) || reads(q.R, name) || q.Select != nil && from(q.Select.From)
}

// joint is a prepared join, or a leaf.
type joint struct {
	in     *input
	kind   string
	l, r   *joint
	on     []aql.Node // conditions, before they are prepared
	after  []aql.Node // conditions on the result of an outer join
	lo, hi int        // which inputs, by index
}

func (j *joint) covers(uses map[*input]bool) bool {
	for in := range uses {
		if in.index < j.lo || in.index >= j.hi {
			return false
		}
	}
	return true
}

func conditions(n aql.Node, out []aql.Node) []aql.Node {
	if n == nil {
		return out
	}
	if o, ok := n.(*aql.Op); ok && o.Op == "AND" {
		return conditions(o.R, conditions(o.L, out))
	}
	return append(out, n)
}

func (sc *scope2) from(s *aql.Source) (*joint, error) {
	if s.Join == "" {
		in, err := sc.input(s)
		if err != nil {
			return nil, err
		}
		in.index = len(sc.inputs)
		for _, x := range sc.inputs {
			if x.name == in.name {
				return nil, fmt.Errorf("%s is read twice; give one of them another name with AS", aql.Name(in.name))
			}
		}
		sc.inputs = append(sc.inputs, in)
		return &joint{in: in, lo: in.index, hi: in.index + 1}, nil
	}
	j := &joint{kind: s.Join, lo: len(sc.inputs)}
	var err error
	if j.l, err = sc.from(s.L); err != nil {
		return nil, err
	}
	if j.r, err = sc.from(s.R); err != nil {
		return nil, err
	}
	j.hi = len(sc.inputs)
	j.on = conditions(s.On, nil)
	for _, u := range s.Using {
		find := func(j *joint) (string, error) {
			at := ""
			for _, in := range sc.inputs[j.lo:j.hi] {
				if in.has(u) {
					if at != "" {
						return "", fmt.Errorf("USING (%s) could mean %s or %s; use ON", aql.Name(u), at, in.name)
					}
					at = in.name
				}
			}
			if at == "" {
				return "", fmt.Errorf("USING (%s) needs a field %[1]s on both sides", aql.Name(u))
			}
			return at, nil
		}
		a, err := find(j.l)
		if err != nil {
			return nil, err
		}
		b, err := find(j.r)
		if err != nil {
			return nil, err
		}
		if j.kind != "FULL" {
			side := b // whose values may be missing
			if j.kind == "RIGHT" {
				side = a
			}
			_, c, err := sc.find([]string{side, u})
			if err != nil {
				return nil, err
			}
			c.twin = true
		}
		j.on = append(j.on, &aql.Op{Op: "=", L: &aql.Col{Path: []string{a, u}}, R: &aql.Col{Path: []string{b, u}}})
	}
	if j.kind == "CROSS" {
		j.kind = "INNER"
	}
	return j, nil
}

func (in *input) has(name string) bool {
	return slices.ContainsFunc(in.cols, func(c *column) bool { return c.name == name })
}

func rowsInput(name string, names []string, kinds []*aql.Field, run func(up *frame) ([][]any, error)) *input {
	in := &input{name: name, run: run, what: aql.Name(name)}
	for i, n := range names {
		in.cols = append(in.cols, &column{name: n, kind: kinds[i]})
	}
	return in
}

// ErrSimple is wrapped by the error for a query that Find cannot do, though RunQuery might.
type ErrSimple struct{ error }

func (e *ErrSimple) Unwrap() error { return e.error }

// ErrUnknown is wrapped by the error for a collection that does not exist.
type ErrUnknown struct{ Name string }

func (e *ErrUnknown) Error() string {
	return fmt.Sprintf("collection %s does not exist", aql.Name(e.Name))
}

func (sc *scope2) input(s *aql.Source) (*input, error) {
	env := sc.env
	in, err := func() (*input, error) {
		if s.Query != nil {
			p, err := env.prepare(s.Query, nil, sc.ctes)
			if err != nil {
				return nil, fmt.Errorf("in %s: %w", aql.Name(s.Alias), err)
			}
			return rowsInput(s.Alias, p.names, p.kinds, p.run), nil
		}
		if s.Finds == nil {
			if c := sc.ctes[s.Name]; c != nil {
				return rowsInput(s.Name, c.names, c.kinds, func(*frame) ([][]any, error) {
					if c.self || c.ready {
						return c.rows, nil
					}
					var err error
					c.rows, err = c.run()
					c.ready = err == nil
					return c.rows, err
				}), nil
			}
			t, err := open(env.Tx, env.Branch, s.Name)
			if err == nil {
				if env.Tx.Allow != nil {
					if err := env.Tx.Allow(s.Name); err != nil {
						return nil, err
					}
				}
				in := &input{name: s.Name, t: t, what: aql.Name(s.Name)}
				for i := range t.Fields {
					in.cols = append(in.cols, &column{name: t.Fields[i].Name, kind: &t.Fields[i], path: t.Fields[i].Name})
				}
				return in, nil
			}
			var unknown *ErrUnknown
			if !errors.As(err, &unknown) {
				return nil, err
			}
			if v, ok, err := getView(env.Tx, s.Name); err != nil {
				return nil, err
			} else if ok {
				return env.view(v)
			}
			if env.Table == nil {
				return nil, err
			}
		}
		if env.Table == nil {
			return nil, errors.New("this cannot be read here")
		}
		if env.Table == nil {
			if s.Finds != nil {
				return nil, errors.New("RECALL and TRACE cannot be used in a trigger")
			}
			return nil, &ErrUnknown{s.Name}
		}
		t, ok, err := env.Table(s.Name, s.Finds)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &ErrUnknown{s.Name}
		}
		kinds := make([]*aql.Field, len(t.Kinds))
		for i, k := range t.Kinds {
			kinds[i] = kindNamed(k)
		}
		in := rowsInput(s.Name, t.Names, kinds, func(*frame) ([][]any, error) { return t.Rows() })
		in.what = t.Name
		return in, nil
	}()
	if err != nil {
		return nil, err
	}
	if s.Alias != "" {
		in.name = s.Alias
	}
	if s.Columns != nil {
		if len(s.Columns) != len(in.cols) {
			return nil, fmt.Errorf("%d names are given for the %d fields of %s", len(s.Columns), len(in.cols), aql.Name(in.name))
		}
		for i, n := range s.Columns {
			in.cols[i].name = n
		}
	}
	return in, nil
}

// find looks for a column by its path from here, adding one reached through references.
func (sc *scope2) find(path []string) (*input, *column, error) {
	in := func(x *input, path []string) (*column, error) {
		i := slices.IndexFunc(x.cols, func(c *column) bool { return c.name == path[0] })
		if len(path) == 1 {
			if i < 0 {
				return nil, nil
			}
			return x.cols[i], nil
		}
		if i < 0 || x.t == nil || x.cols[i].kind.References == "" {
			return nil, nil
		}
		full := x.cols[i].path + aql.PathSep + strings.Join(path[1:], aql.PathSep)
		for _, c := range x.cols {
			if c.path == full {
				return c, nil
			}
		}
		k, err := x.t.resolve(full)
		if err != nil {
			return nil, err
		}
		c := &column{kind: k, path: full} // without a name, so that * leaves it out
		x.cols = append(x.cols, c)
		return c, nil
	}
	if len(path) > 1 {
		for _, x := range sc.inputs {
			if x.name == path[0] {
				c, err := in(x, path[1:])
				if err == nil && c == nil {
					if len(path) == 2 {
						err = fmt.Errorf("%s has no field %s", aql.Name(x.name), aql.Name(path[1]))
					} else {
						err = fmt.Errorf("%s cannot be followed from %s", strings.Join(path[1:], "."), aql.Name(x.name))
					}
				}
				return x, c, err
			}
		}
	}
	var from *input
	var found *column
	for _, x := range sc.inputs {
		c, err := in(x, path)
		if err != nil {
			return nil, nil, err
		}
		if c == nil || c.twin {
			continue
		}
		if found != nil {
			return nil, nil, fmt.Errorf("%s and %s both have a field %s; write which one, as in %[1]s.%[3]s", aql.Name(from.name), aql.Name(x.name), strings.Join(path, "."))
		}
		from, found = x, c
	}
	return from, found, nil
}

// place moves a condition down to the sources that it is about.
func (sc *scope2) place(j *joint, n aql.Node, uses map[*input]bool) error {
	switch {
	case j.in != nil:
		return sc.filter(j.in, n)
	case (j.kind == "INNER" || j.kind == "LEFT") && j.l.covers(uses):
		return sc.place(j.l, n, uses)
	case (j.kind == "INNER" || j.kind == "RIGHT") && j.r.covers(uses):
		return sc.place(j.r, n, uses)
	case j.kind == "INNER":
		j.on = append(j.on, n)
	default:
		j.after = append(j.after, n)
	}
	return nil
}

var turned = map[string]string{"=": "=", "!=": "!=", "<": ">", "<=": ">=", ">": "<", ">=": "<="}

// filter keeps a condition with the only source it is about, for Find if it can check it.
func (sc *scope2) filter(in *input, n aql.Node) error {
	in.texts = append(in.texts, Text(n))
	if in.t != nil {
		if p, ok, err := sc.pushable(in, n); err != nil {
			return err
		} else if ok {
			in.push = append(in.push, p)
			return nil
		}
	}
	x, err := sc.condition(n)
	in.keep = append(in.keep, x)
	return err
}

func (sc *scope2) pushable(in *input, n aql.Node) (p pushed, ok bool, err error) {
	field := func(n aql.Node) (string, *aql.Field) {
		c, ok := n.(*aql.Col)
		if !ok {
			return "", nil
		}
		if x, c, err := sc.find(c.Path); err == nil && x == in {
			return c.path, c.kind
		}
		return "", nil
	}
	if x, isNull := n.(*aql.IsNull); isNull {
		f, _ := field(x.X)
		return pushed{field: f, op: "IS NULL"}, f != "", nil
	}
	o, isOp := n.(*aql.Op)
	if !isOp || o.L == nil {
		return p, false, nil
	}
	op, l, r := o.Op, o.L, o.R
	text := op == "LIKE" || op == "CONTAINS" || op == "STARTS WITH" || op == "ENDS WITH"
	if turned[op] == "" && !text {
		return p, false, nil
	}
	for range 2 {
		if f, kind := field(l); f != "" {
			before := maps.Clone(sc.uses)
			clear(sc.uses)
			with, err := sc.expr(r)
			free := len(sc.uses) == 0
			sc.uses = before
			if err != nil {
				return p, false, err
			}
			if !free {
				return p, false, nil
			}
			if err := sc.beside(op, &with, kind); err != nil {
				return p, false, err
			}
			fits := kind.Type == with.kind.Type || kind.Type != "TEXT" && isNumber(kind) && isNumber(with.kind)
			return pushed{f, op, with}, fits, nil
		}
		if text {
			break
		}
		l, r, op = r, l, turned[op]
	}
	return p, false, nil
}

// condition prepares an expression that must be true or false.
func (sc *scope2) condition(n aql.Node) (expr, error) {
	x, err := sc.expr(n)
	if err == nil && x.kind.Type != "BOOL" && !loose(x.kind) {
		err = fmt.Errorf("%s is %s, where a condition is needed", Text(n), x.kind.Type)
	}
	return x, err
}

func holds(list []expr, f *frame) (bool, error) {
	for _, x := range list {
		v, err := x.get(f)
		if err != nil || v != true {
			return false, err
		}
	}
	return true, nil
}

// reorder puts sources joined only by conditions into an order in which each is connected
// to those before it, if there is one.
func reorder(sc *scope2, j *joint) (*joint, error) {
	var leaves []*joint
	var on []aql.Node
	var walk func(j *joint) bool
	walk = func(j *joint) bool {
		if j.in != nil {
			leaves = append(leaves, j)
			return true
		}
		if j.kind != "INNER" || j.after != nil {
			return false
		}
		on = append(on, j.on...)
		return walk(j.l) && walk(j.r)
	}
	if !walk(j) || len(leaves) < 3 {
		return j, nil
	}
	uses := make([]map[*input]bool, len(on))
	for i, n := range on {
		var err error
		if uses[i], err = sc.about(n); err != nil {
			return nil, err
		}
	}
	done := map[*input]bool{leaves[0].in: true}
	at, rest := leaves[0], leaves[1:]
	for len(rest) > 0 {
		pick := 0
	find:
		for i, l := range rest {
			for k, n := range on {
				if o, ok := n.(*aql.Op); !ok || o.Op != "=" || !uses[k][l.in] {
					continue
				}
				linked := len(uses[k]) > 1
				for u := range uses[k] {
					linked = linked && (done[u] || u == l.in)
				}
				if linked {
					pick = i
					break find
				}
			}
		}
		l := rest[pick]
		rest = slices.Delete(slices.Clone(rest), pick, pick+1)
		done[l.in] = true
		at = &joint{kind: "INNER", l: at, r: l, lo: 0, hi: len(leaves)}
		for k, n := range on {
			if n == nil {
				continue
			}
			all := true
			for u := range uses[k] {
				all = all && done[u]
			}
			if all {
				at.on = append(at.on, n)
				on[k] = nil
			}
		}
	}
	return at, nil
}

// about finds which sources an expression needs.
func (sc *scope2) about(n aql.Node) (map[*input]bool, error) {
	before, quiet := sc.uses, sc.quiet
	sc.uses, sc.quiet = map[*input]bool{}, true
	_, err := sc.expr(n)
	uses := sc.uses
	sc.uses, sc.quiet = before, quiet
	return uses, err
}

func (sc *scope2) sorts(list []aql.Sort) (out []sorter, err error) {
	for _, s := range list {
		x := sorter{desc: s.Desc, last: s.Nulls == "LAST" || s.Nulls == "" && s.Desc}
		if l, ok := s.By.(*aql.Lit); ok && sc.outputs != nil {
			n, ok := l.Value.V.(int64)
			if !ok || n < 1 || int(n) > len(sc.outputs) {
				return nil, errors.New("ORDER BY needs a field, or the position of one of the results")
			}
			x.expr = sc.outputs[n-1].expr
		} else if c, ok := s.By.(*aql.Col); ok && len(c.Path) == 1 && slices.ContainsFunc(sc.outputs, func(o output) bool { return o.name == c.Path[0] }) {
			x.expr = sc.outputs[slices.IndexFunc(sc.outputs, func(o output) bool { return o.name == c.Path[0] })].expr
		} else if x.expr, err = sc.expr(s.By); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

type sorter struct {
	expr
	desc, last bool // last puts missing values last
}

func compareKeys(a, b []any, by []sorter) int {
	for i, s := range by {
		x, y := a[i], b[i]
		if x == nil || y == nil {
			if x == nil && y == nil {
				continue
			}
			if (x == nil) == s.last {
				return 1
			}
			return -1
		}
		if c := compareAny(x, y); c != 0 {
			if s.desc {
				return -c
			}
			return c
		}
	}
	return 0
}

// compareAny orders values, those of different types by type.
func compareAny(x, y any) int {
	if c, ok := compare2(x, y); ok {
		return c
	}
	rank := func(v any) int {
		switch v.(type) {
		case bool:
			return 0
		case string:
			return 2
		}
		return 1
	}
	return rank(x) - rank(y)
}

// compare2 compares two values that are not missing. A FLOAT beside a DECIMAL is taken for
// the number it was written as.
func compare2(x, y any) (int, bool) {
	if f, ok := x.(float64); ok {
		if d, ok := y.(aql.Decimal); ok {
			if n, ok := aql.Near(f); ok {
				return aql.Compare(aql.Value{V: n}, aql.Value{V: d})
			}
			return aql.Compare(aql.Value{V: f}, aql.Value{V: d.Float()})
		}
	}
	if _, ok := x.(aql.Decimal); ok {
		if _, ok := y.(float64); ok {
			c, ok := compare2(y, x)
			return -c, ok
		}
	}
	return aql.Compare(aql.Value{V: x}, aql.Value{V: y})
}

// sort orders rows by what by gives for the rows of on.
func (env *Env) sort(rows, on [][]any, by []sorter, up *frame) ([][]any, error) {
	start := time.Now()
	type item struct{ row, keys []any }
	items := make([]item, len(rows))
	f := &frame{up: up}
	for i := range rows {
		f.row = on[i]
		keys := make([]any, len(by))
		for j, s := range by {
			var err error
			if keys[j], err = s.get(f); err != nil {
				return nil, err
			}
		}
		items[i] = item{rows[i], keys}
	}
	slices.SortStableFunc(items, func(a, b item) int { return compareKeys(a.keys, b.keys, by) })
	out := make([][]any, len(rows))
	for i, it := range items {
		out[i] = it.row
	}
	env.done(len(rows), start, "sort")
	return out, nil
}

func alike2(a, b aql.Node) bool { return reflect.DeepEqual(a, b) }

// Views.

type view struct{ Name, Text string }

func getView(tx *engine.Tx, name string) (view, bool, error) {
	if _, err := tx.Collection(kv.Views); errors.Is(err, engine.ErrNoCollection) {
		return view{}, false, nil
	}
	return kv.Get[view](tx, kv.Views, name)
}

func (env *Env) view(v view) (*input, error) {
	if env.views > 50 {
		return nil, fmt.Errorf("view %s reads itself", aql.Name(v.Name))
	}
	sts, err := aql.ParseFull(v.Text, nil)
	if err != nil {
		return nil, fmt.Errorf("view %s: %w", aql.Name(v.Name), err)
	}
	q, ok := sts[0].(aql.Query)
	if !ok {
		return nil, fmt.Errorf("%w: view %s is not a query", engine.ErrCorrupt, aql.Name(v.Name))
	}
	inner := *env
	inner.views++
	inner.firing = nil
	p, err := inner.prepare(&q, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("view %s: %w", aql.Name(v.Name), err)
	}
	return rowsInput(v.Name, p.names, p.kinds, p.run), nil
}

// CreateView keeps a query under a name.
func CreateView(env Env, q aql.CreateView) error {
	if ok, err := Exists(env.Tx, q.Name); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("%s is a collection", aql.Name(q.Name))
	}
	if _, ok, err := getView(env.Tx, q.Name); err != nil {
		return err
	} else if ok && !q.Replace {
		return fmt.Errorf("view %s already exists; use CREATE OR REPLACE VIEW", aql.Name(q.Name))
	}
	p, err := env.prepare(&q.Query, nil, nil)
	if err != nil {
		return err
	}
	for i, n := range p.names {
		if slices.Contains(p.names[:i], n) {
			return fmt.Errorf("two results are called %s; name one with AS", aql.Name(n))
		}
	}
	if _, err := env.Tx.CreateCollection(kv.Views); err != nil && !errors.Is(err, engine.ErrCollectionExists) {
		return err
	}
	if err := kv.Put(env.Tx, kv.Views, q.Name, view{q.Name, q.Text}); err != nil {
		return err
	}
	in, err := env.view(view{q.Name, q.Text}) // it must not now read itself
	_ = in
	if err == nil && q.Replace {
		err = checkTriggers(env.Tx)
	}
	return err
}

func DropView(tx *engine.Tx, q aql.DropView) (bool, error) {
	_, ok, err := getView(tx, q.Name)
	if err != nil || !ok {
		if err == nil && !q.IfExists {
			err = fmt.Errorf("there is no view %s", aql.Name(q.Name))
		}
		return false, err
	}
	if err := kv.Delete(tx, kv.Views, q.Name); err != nil {
		return false, err
	}
	return true, checkTriggers(tx)
}

// Views lists the views and their queries.
func Views(tx *engine.Tx) (out [][2]string, err error) {
	if _, err := tx.Collection(kv.Views); errors.Is(err, engine.ErrNoCollection) {
		return nil, nil
	}
	err = kv.Scan(tx, kv.Views, "", func(_ string, v view) error { out = append(out, [2]string{v.Name, v.Text}); return nil })
	return out, err
}

// IsView reports whether there is a view of a name.
func IsView(tx *engine.Tx, name string) (bool, error) {
	_, ok, err := getView(tx, name)
	return ok, err
}
