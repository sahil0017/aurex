package record

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sahil0017/aurex/query/aql"
)

// ready is a prepared join, or a source by itself.
type ready struct {
	*joint
	l, r *ready
	eq   [][2]expr // values that must be equal, of the left and the right
	rest []expr
	post []expr
	// probe is the field of the right source that the first of eq is, if it has an index.
	probe string
	// lacks is that field if it has none.
	lacks string
}

// selects prepares one SELECT, with the order and limits of the query it is.
func (env *Env) selects(q *aql.Query, up *scope2, ctes map[string]*cte) (*prepared, error) {
	s, out := q.Select, &prepared{}
	sc := &scope2{env: env, up: up, ctes: ctes, outer: &out.outer, uses: map[*input]bool{}}
	var from *joint
	var err error
	if s.From != nil {
		if from, err = sc.from(s.From); err != nil {
			return nil, err
		}
		// Conditions of joins go down first, then those of WHERE.
		var settle func(j *joint) error
		settle = func(j *joint) error {
			if j.in != nil {
				return nil
			}
			on := j.on
			j.on = nil
			sc.where = "ON"
			for _, n := range on {
				uses, err := sc.about(n)
				if err != nil {
					return err
				}
				if !j.covers(uses) {
					return fmt.Errorf("the condition %s is on something joined later", Text(n))
				}
				switch {
				case (j.kind == "INNER" || j.kind == "RIGHT") && j.l.covers(uses):
					err = sc.place(j.l, n, uses)
				case (j.kind == "INNER" || j.kind == "LEFT") && j.r.covers(uses):
					err = sc.place(j.r, n, uses)
				default:
					j.on = append(j.on, n)
				}
				if err != nil {
					return err
				}
			}
			if err := settle(j.l); err != nil {
				return err
			}
			return settle(j.r)
		}
		if err := settle(from); err != nil {
			return nil, err
		}
	}
	sc.where = "WHERE"
	var where []expr // without any source
	for _, n := range conditions(s.Where, nil) {
		if from == nil {
			x, err := sc.condition(n)
			if err != nil {
				return nil, err
			}
			where = append(where, x)
			continue
		}
		uses, err := sc.about(n)
		if err != nil {
			return nil, err
		}
		if err := sc.place(from, n, uses); err != nil {
			return nil, err
		}
	}
	var read *ready
	if from != nil {
		if from, err = reorder(sc, from); err != nil {
			return nil, err
		}
		if read, err = sc.ready(from); err != nil {
			return nil, err
		}
	}
	sc.where = ""

	// What * stands for, and what the results are called.
	var items []aql.Item
	for _, it := range s.Items {
		if !it.Star {
			items = append(items, it)
			continue
		}
		if s.From == nil {
			return nil, errors.New("* needs something to read FROM")
		}
		hit := false
		for _, in := range sc.inputs {
			if it.Of != "" && in.name != it.Of {
				continue
			}
			hit = true
			for _, c := range in.cols {
				if c.name != "" && (it.Of != "" || !c.twin) {
					items = append(items, aql.Item{X: &aql.Col{Path: []string{in.name, c.name}}, Star: true})
				}
			}
		}
		if !hit {
			return nil, fmt.Errorf("nothing here is called %s", aql.Name(it.Of))
		}
	}
	uses := map[string]int{}
	for _, it := range items {
		if c, ok := it.X.(*aql.Col); ok && it.As == "" {
			uses[c.Path[len(c.Path)-1]]++
		}
	}
	for _, it := range items {
		name := it.As
		if c, ok := it.X.(*aql.Col); ok && name == "" {
			last := c.Path[len(c.Path)-1]
			switch {
			case uses[last] == 1 && (s.Short || it.Star && len(sc.inputs) == 1):
				name = last
			default:
				name = strings.Join(c.Path, ".")
			}
		} else if name == "" {
			name = Text(it.X)
		}
		out.names = append(out.names, name)
	}

	// Totals and windows are worked out before the results, and stand for themselves in them.
	var groups []expr
	var groupNodes []aql.Node
	sc.where = "GROUP BY"
	for _, n := range s.GroupBy {
		if l, ok := n.(*aql.Lit); ok {
			i, ok := l.Value.V.(int64)
			if !ok || i < 1 || int(i) > len(items) {
				return nil, errors.New("GROUP BY needs a field, or the position of one of the results")
			}
			n = items[i-1].X
		} else if c, ok := n.(*aql.Col); ok && len(c.Path) == 1 {
			if _, found, _ := sc.find(c.Path); found == nil {
				for _, it := range items {
					if it.As == c.Path[0] {
						n = it.X
					}
				}
			}
		}
		x, err := sc.expr(n)
		if err != nil {
			return nil, err
		}
		groups, groupNodes = append(groups, x), append(groupNodes, n)
	}
	grouped := s.GroupBy != nil || s.Having != nil
	look := func(n aql.Node) {
		aql.Each(n, func(n aql.Node) bool { grouped = grouped || aql.IsTotal(n); return true })
	}
	for _, it := range items {
		look(it.X)
	}
	for _, o := range q.Order {
		look(o.By)
	}
	var totals []*counted
	var windows []*window
	base := new(int) // where windows start in a row
	plain := *sc     // as sources are
	plain.special = nil
	allowed, inWindow := false, false
	sc.where = "HAVING"
	sc.special = func(n aql.Node) (*expr, error) {
		if grouped {
			for i, g := range groupNodes {
				hit := alike2(n, g)
				if a, ok := n.(*aql.Col); ok && !hit {
					if b, ok := g.(*aql.Col); ok {
						_, x, _ := plain.find(a.Path)
						_, y, _ := plain.find(b.Path)
						hit = x != nil && x == y
					}
				}
				if hit {
					return &expr{get: func(f *frame) (any, error) { return f.row[i], nil }, kind: groups[i].kind}, nil
				}
			}
		}
		c, ok := n.(*aql.Call)
		if !ok {
			return nil, nil
		}
		if aql.IsTotal(n) {
			at := slices.IndexFunc(totals, func(t *counted) bool { return alike2(t.n, c) })
			if at < 0 {
				plain.where = "in another"
				t, err := plain.total(c)
				if err != nil {
					return nil, err
				}
				at = len(totals)
				totals = append(totals, t)
			}
			return &expr{get: func(f *frame) (any, error) { return f.row[len(groups)+at], nil }, kind: totals[at].shown()}, nil
		}
		if c.Over == nil || !allowed {
			return nil, nil
		}
		if inWindow {
			return nil, errors.New("one window cannot be used in another")
		}
		at := slices.IndexFunc(windows, func(w *window) bool { return alike2(w.n, c) })
		if at < 0 {
			inWindow = true
			w, err := sc.window(c)
			inWindow = false
			if err != nil {
				return nil, err
			}
			at = len(windows)
			windows = append(windows, w)
		}
		return &expr{get: func(f *frame) (any, error) { return f.row[*base+at], nil }, kind: windows[at].kind}, nil
	}
	sc.final = grouped
	var having *expr
	if s.Having != nil {
		x, err := sc.condition(s.Having)
		if err != nil {
			return nil, err
		}
		having = &x
	}
	allowed, sc.where = true, "the results"
	var results []expr
	for i, it := range items {
		x, err := sc.expr(it.X)
		if err != nil {
			return nil, err
		}
		results = append(results, x)
		out.kinds = append(out.kinds, x.kind)
		sc.outputs = append(sc.outputs, output{out.names[i], x})
	}
	sc.where = "ORDER BY"
	order, err := sc.sorts(q.Order)
	if err != nil {
		return nil, err
	}

	// Only now is it known which fields are needed.
	width := 0
	for _, in := range sc.inputs {
		width = in.layout(width)
	}
	if *base = width; grouped {
		*base = len(groups) + len(totals)
	}
	if read != nil {
		env.describe(read)
	}
	if grouped {
		env.plan("total by %s", texts2(groupNodes, "all together"))
	}
	if windows != nil {
		env.plan("work out %s over windows", plural2(len(windows), "function"))
	}
	if order != nil {
		env.plan("sort")
	}
	most := -1 // rows that are enough
	if q.Limit != nil && !grouped && windows == nil && order == nil && !s.Distinct {
		most = *q.Limit + q.Offset
	}
	out.run = func(up *frame) ([][]any, error) {
		f := &frame{up: up}
		rows := [][]any{make([]any, width)}
		if read != nil {
			var err error
			if rows, err = env.read(read, width, up, nil, most); err != nil {
				return nil, err
			}
		} else {
			f.row = rows[0]
			if ok, err := holds(where, f); err != nil {
				return nil, err
			} else if !ok {
				rows = nil
			}
		}
		if grouped {
			var err error
			if rows, err = env.total(rows, groups, totals, having, up); err != nil {
				return nil, err
			}
		}
		if windows != nil {
			var err error
			if rows, err = env.windows(rows, *base, windows, up); err != nil {
				return nil, err
			}
		}
		if order == nil && !s.Distinct {
			rows = cut(rows, q)
		}
		made := make([][]any, len(rows))
		cells := make([]any, len(rows)*len(results))
		for i, r := range rows {
			if i&1023 == 0 {
				if err := env.stopped(); err != nil {
					return nil, err
				}
			}
			row := cells[:len(results):len(results)]
			cells = cells[len(results):]
			f.row = r
			for j, x := range results {
				var err error
				if row[j], err = x.get(f); err != nil {
					return nil, err
				}
			}
			made[i] = row
		}
		if s.Distinct {
			rows = slices.Clone(rows)
			seen := make(map[string]bool, len(made))
			var space []byte
			n := 0
			for i, r := range made {
				space = rowKey(space[:0], r)
				if !seen[string(space)] {
					seen[string(space)] = true
					made[n], rows[n] = r, rows[i]
					n++
				}
			}
			made, rows = made[:n], rows[:n]
		}
		if order != nil {
			var err error
			if made, err = env.sort(made, rows, order, up); err != nil {
				return nil, err
			}
		}
		if order != nil || s.Distinct {
			made = cut(made, q)
		}
		return made, nil
	}
	return out, nil
}

func texts2(ns []aql.Node, none string) string {
	if len(ns) == 0 {
		return none
	}
	var out []string
	for _, n := range ns {
		out = append(out, Text(n))
	}
	return strings.Join(out, ", ")
}

func plural2(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// layout gives the columns of a source their places in a row.
func (in *input) layout(at int) int {
	for _, c := range in.cols {
		if in.t == nil || c.used {
			c.at = at
			at++
		}
	}
	return at
}

func (sc *scope2) ready(j *joint) (*ready, error) {
	r := &ready{joint: j}
	if j.in != nil {
		return r, nil
	}
	var err error
	if r.l, err = sc.ready(j.l); err != nil {
		return nil, err
	}
	if r.r, err = sc.ready(j.r); err != nil {
		return nil, err
	}
	inside := func(j *joint) map[*input]bool {
		m := map[*input]bool{}
		var walk func(j *joint)
		walk = func(j *joint) {
			if j.in != nil {
				m[j.in] = true
				return
			}
			walk(j.l)
			walk(j.r)
		}
		walk(j)
		return m
	}
	left, right := inside(j.l), inside(j.r)
	only := func(uses, side map[*input]bool) bool {
		for u := range uses {
			if !side[u] {
				return false
			}
		}
		return len(uses) > 0
	}
	sc.where = "ON"
	for _, n := range j.on {
		if o, ok := n.(*aql.Op); ok && o.Op == "=" {
			a, b := o.L, o.R
			ua, err := sc.about(a)
			if err != nil {
				return nil, err
			}
			ub, err := sc.about(b)
			if err != nil {
				return nil, err
			}
			if only(ua, right) && only(ub, left) {
				a, b, ua, ub = b, a, ub, ua
			}
			if only(ua, left) && only(ub, right) {
				x, err := sc.expr(a)
				if err != nil {
					return nil, err
				}
				y, err := sc.expr(b)
				if err != nil {
					return nil, err
				}
				if _, err := sc.compare("=", x, y, Text(a), Text(b)); err != nil {
					return nil, err
				}
				if err := sc.beside("=", &x, y.kind); err != nil {
					return nil, err
				}
				if err := sc.beside("=", &y, x.kind); err != nil {
					return nil, err
				}
				if c, ok := b.(*aql.Col); ok && len(r.eq) == 0 && j.r.in != nil && j.r.in.t != nil {
					if _, col, _ := sc.find(c.Path); col != nil && (x.kind.Type == col.kind.Type || isNumber(x.kind) && isNumber(col.kind)) {
						if j.r.in.t.finds(col.path) {
							r.probe = col.path
						} else if !strings.Contains(col.path, aql.PathSep) {
							r.lacks = col.path
						}
					}
				}
				r.eq = append(r.eq, [2]expr{x, y})
				continue
			}
		}
		x, err := sc.condition(n)
		if err != nil {
			return nil, err
		}
		r.rest = append(r.rest, x)
	}
	sc.where = "WHERE"
	for _, n := range j.after {
		x, err := sc.condition(n)
		if err != nil {
			return nil, err
		}
		r.post = append(r.post, x)
	}
	return r, nil
}

// finds reports whether an index, or the primary key, leads to the records with a value.
func (t *table) finds(field string) bool {
	return field == t.primary().Name || slices.ContainsFunc(t.Indexes, func(x Index) bool { return x.Fields[0] == field })
}

func (env *Env) describe(r *ready) {
	if r.in != nil {
		what := "read " + r.in.what
		if r.in.texts != nil {
			what += ", keeping those where " + strings.Join(r.in.texts, " AND ")
		}
		env.plan("%s", what)
		return
	}
	env.describe(r.l)
	env.describe(r.r)
	env.plan("%s", r.how())
}

func (r *ready) how() string {
	how := "join them"
	if r.kind != "INNER" {
		how = strings.ToLower(r.kind) + " join them"
	}
	switch {
	case r.eq != nil:
		how += " by a hash table"
	case r.rest != nil:
		how += " by comparing each pair"
	default:
		how += " in every combination"
	}
	return how
}

// read returns rows of the given width, with what a source or join finds in its place.
// probe is more for the source to be equal to. most, unless negative, is enough.
func (env *Env) read(r *ready, width int, up *frame, probe *aql.Comparison, most int) (rows [][]any, err error) {
	if err := env.stopped(); err != nil {
		return nil, err
	}
	if r.in != nil {
		return env.load(r.in, width, up, probe, most)
	}
	left, err := env.read(r.l, width, up, nil, -1)
	if err != nil {
		return nil, err
	}
	if len(left) == 0 && (r.kind == "INNER" || r.kind == "LEFT") {
		return nil, nil
	}
	var right [][]any
	found := false
	if r.probe != "" && (r.kind == "INNER" || r.kind == "LEFT") {
		if right, found, err = env.probe(r, width, up, left); err != nil {
			return nil, err
		}
	}
	if !found {
		if right, err = env.read(r.r, width, up, nil, -1); err != nil {
			return nil, err
		}
	}
	if r.lacks != "" && len(left) <= fewValues && (r.kind == "INNER" || r.kind == "LEFT") {
		defer func() {
			wasted(env.Tx, func() string {
				return fmt.Sprintf("CREATE INDEX by_%s ON %s (%s)", plain(r.lacks), aql.Name(r.r.in.t.Name), aql.Name(r.lacks))
			}, len(right), len(rows))
		}()
	}
	start := time.Now()
	f := &frame{up: up}
	keys := func(side int, row []any, space []byte) ([]byte, bool, error) {
		f.row = row
		for _, e := range r.eq {
			v, err := e[side].get(f)
			if err != nil || v == nil {
				return nil, false, err
			}
			space = appendSame(space, v)
		}
		return space, true, nil
	}
	var table map[string][]int
	var space []byte
	if r.eq != nil {
		table = make(map[string][]int, len(right))
		for i, row := range right {
			k, ok, err := keys(1, row, space[:0])
			if err != nil {
				return nil, err
			}
			if ok {
				table[string(k)] = append(table[string(k)], i)
				space = k
			}
		}
	}
	every := make([]int, 0)
	if r.eq == nil {
		for i := range right {
			every = append(every, i)
		}
	}
	// The places of the right side, which are the ones it has filled.
	var spots []int
	var walk func(j *joint)
	walk = func(j *joint) {
		if j.in == nil {
			walk(j.l)
			walk(j.r)
			return
		}
		for _, c := range j.in.cols {
			if j.in.t == nil || c.used {
				spots = append(spots, c.at)
			}
		}
	}
	walk(r.joint.r)
	var out [][]any
	put := func(row []any) (bool, error) {
		f.row = row
		ok, err := holds(r.post, f)
		if ok {
			out = append(out, row)
			if len(out) > mostRows {
				return false, errRows
			}
		}
		return ok, err
	}
	matched := make([]bool, len(right))
	tried := 0
	for _, l := range left {
		among := every
		if r.eq != nil {
			k, ok, err := keys(0, l, space[:0])
			if err != nil {
				return nil, err
			}
			if among = nil; ok {
				among = table[string(k)]
				space = k
			}
		}
		hit := false
		for _, i := range among {
			if tried++; tried&4095 == 0 {
				if err := env.stopped(); err != nil {
					return nil, err
				}
			}
			row := slices.Clone(l)
			for _, s := range spots {
				row[s] = right[i][s]
			}
			f.row = row
			if ok, err := holds(r.rest, f); err != nil {
				return nil, err
			} else if !ok {
				continue
			}
			hit, matched[i] = true, true
			if _, err := put(row); err != nil {
				return nil, err
			}
		}
		if !hit && (r.kind == "LEFT" || r.kind == "FULL") {
			if _, err := put(l); err != nil {
				return nil, err
			}
		}
		if most >= 0 && len(out) >= most && r.kind != "FULL" && r.kind != "RIGHT" {
			break
		}
	}
	if r.kind == "RIGHT" || r.kind == "FULL" {
		for i, row := range right {
			if !matched[i] {
				if _, err := put(row); err != nil {
					return nil, err
				}
			}
		}
	}
	env.done(len(out), start, "%s", r.how())
	return out, nil
}

// fewValues is how many are looked up by an index, rather than reading everything.
const fewValues = 200

// probe reads only the records of the right side that the left leads to, if they are few.
func (env *Env) probe(r *ready, width int, up *frame, left [][]any) ([][]any, bool, error) {
	f := &frame{up: up}
	seen := map[string]any{}
	var order []any
	for _, l := range left {
		f.row = l
		v, err := r.eq[0][0].get(f)
		if err != nil {
			return nil, false, err
		}
		if v == nil {
			continue
		}
		k := string(appendSame(nil, v))
		if _, ok := seen[k]; !ok {
			if len(seen) == fewValues {
				return nil, false, nil
			}
			seen[k] = v
			order = append(order, v)
		}
	}
	quiet := *env
	quiet.steps = nil
	start := time.Now()
	var out [][]any
	for _, v := range order {
		rows, err := quiet.load(r.r.in, width, up, &aql.Comparison{Field: r.probe, Op: "=", Value: aql.Value{V: v}, Found: true}, -1)
		if err != nil {
			return nil, false, err
		}
		out = append(out, rows...)
	}
	env.done(len(out), start, "find those of %s for %s by their %s", r.r.in.what, plural2(len(order), "value"), aql.PathName(r.probe))
	return out, true, nil
}

// load reads a source.
func (env *Env) load(in *input, width int, up *frame, probe *aql.Comparison, most int) ([][]any, error) {
	start := time.Now()
	var rows [][]any
	var err error
	var spots []int
	if in.t == nil {
		for _, c := range in.cols {
			spots = append(spots, c.at)
		}
		if in.rows != nil {
			rows = in.rows
		} else if rows, err = in.run(up); err != nil {
			return nil, err
		} else if up != nil && !env.recursing { // it will be read again for the next row
			in.rows = rows
		}
	} else if rows, spots, err = env.records(in, up, probe, most); err != nil {
		return nil, err
	}
	direct := len(spots) == width
	for i, s := range spots {
		direct = direct && s == i
	}
	f := &frame{up: up}
	out := rows
	if !direct || in.keep != nil {
		out = make([][]any, 0, len(rows))
		for i, r := range rows {
			if i&4095 == 0 {
				if err := env.stopped(); err != nil {
					return nil, err
				}
			}
			if !direct {
				full := make([]any, width)
				for j, s := range spots {
					full[s] = r[j]
				}
				r = full
			}
			f.row = r
			if ok, err := holds(in.keep, f); err != nil {
				return nil, err
			} else if ok {
				out = append(out, r)
			}
		}
	}
	if env.steps != nil {
		what := "read " + in.what
		if in.texts != nil {
			what += ", keeping those where " + strings.Join(in.texts, " AND ")
		}
		env.done(len(out), start, "%s", what)
	}
	return out, nil
}

// records reads a collection with Find.
func (env *Env) records(in *input, up *frame, probe *aql.Comparison, most int) (rows [][]any, spots []int, err error) {
	q := aql.Find{Collection: in.t.Name}
	for _, c := range in.cols {
		if c.used {
			q.Fields = append(q.Fields, c.path)
			spots = append(spots, c.at)
		}
	}
	needed := len(q.Fields)
	if needed == 0 {
		q.Fields = []string{in.t.primary().Name}
	}
	f := &frame{up: up}
	var hashed []pushed // for a table of this collection
	var values []any
	add := func(c *aql.Comparison) {
		if q.Where == nil {
			q.Where = c
		} else {
			q.Where = aql.And{L: q.Where, R: c}
		}
	}
	for _, p := range in.push {
		c := &aql.Comparison{Field: p.field, Op: p.op, Found: true}
		if p.op != "IS NULL" {
			v, err := p.with.get(f)
			if err != nil {
				return nil, nil, err
			}
			if v == nil {
				return nil, spots, nil // comparing with a missing value is never true
			}
			c.Value = aql.Value{V: v}
			if p.op == "=" && !p.with.lit && up != nil {
				hashed, values = append(hashed, p), append(values, v)
				if in.t.finds(p.field) {
					hashed = nil
					in.runs = math.MinInt // an index does better
				}
			}
		}
		add(c)
	}
	// A collection that is looked through again and again for equal values, without an
	// index, is put in a table in memory.
	if hashed != nil && probe == nil {
		if in.runs++; in.runs > 3 {
			return env.hashed(in, q.Fields, needed, spots, hashed, values, f)
		}
	}
	if probe != nil {
		add(probe)
	}
	if most > 0 && in.keep == nil {
		q.Limit = most
	}
	if in.keep == nil && most == 0 {
		return nil, spots, nil
	}
	_, rows, err = Find(env.Tx, env.Branch, q)
	return rows, spots, err
}

func (env *Env) hashed(in *input, fields []string, needed int, spots []int, by []pushed, values []any, f *frame) ([][]any, []int, error) {
	if in.table == nil {
		q := aql.Find{Collection: in.t.Name, Fields: slices.Clone(fields)}
		for _, p := range in.push {
			q.Fields = append(q.Fields, p.field)
		}
		_, rows, err := Find(env.Tx, env.Branch, q)
		if err != nil {
			return nil, nil, err
		}
		in.table = make(map[string][][]any, len(rows))
		for _, r := range rows {
			var key []byte
			none := false
			for i, p := range in.push {
				if slices.ContainsFunc(by, func(x pushed) bool { return x.field == p.field && x.op == p.op }) {
					v := r[len(fields)+i]
					none = none || v == nil
					key = appendSame(key, v)
				}
			}
			if !none {
				in.table[string(key)] = append(in.table[string(key)], r)
			}
		}
	}
	var key []byte
	for _, p := range in.push { // in the same order
		for i, x := range by {
			if x.field == p.field && x.op == p.op {
				key = appendSame(key, values[i])
				break
			}
		}
	}
	var out [][]any
	for _, r := range in.table[string(key)] {
		ok := true
		for i, p := range in.push {
			v := r[len(fields)+i]
			if p.op == "IS NULL" {
				ok = ok && v == nil
				continue
			}
			if !ok || v == nil {
				ok = false
				break
			}
			w, err := p.with.get(f)
			if err != nil {
				return nil, nil, err
			}
			if test := tests[p.op]; test != nil {
				c, same := compare2(v, w)
				ok = same && test(c)
			} else {
				c := aql.Comparison{Op: p.op, Value: aql.Value{V: w}}
				ok = c.Test(aql.Value{V: v}) == aql.True
			}
		}
		if ok {
			out = append(out, r[:max(needed, 1)])
		}
	}
	return out, spots, nil
}

// total puts rows into groups. What it returns has the values that make a group, then its
// totals.
func (env *Env) total(rows [][]any, by []expr, totals []*counted, having *expr, up *frame) ([][]any, error) {
	start := time.Now()
	type group struct {
		row    []any
		totals []totalOf
	}
	all := map[string]*group{}
	var order []*group
	make2 := func() *group {
		g := &group{row: make([]any, len(by)+len(totals)), totals: make([]totalOf, len(totals))}
		order = append(order, g)
		return g
	}
	if len(by) == 0 {
		all[""] = make2()
	}
	f := &frame{up: up}
	values := make([]any, len(by))
	var key []byte
	for i, r := range rows {
		if i&4095 == 0 {
			if err := env.stopped(); err != nil {
				return nil, err
			}
		}
		f.row = r
		key = key[:0]
		for i, x := range by {
			v, err := x.get(f)
			if err != nil {
				return nil, err
			}
			values[i] = v
			key = appendSame(key, v)
		}
		g := all[string(key)]
		if g == nil {
			g = make2()
			copy(g.row, values)
			all[string(key)] = g
		}
		for i, t := range totals {
			if err := t.add(&g.totals[i], f); err != nil {
				return nil, err
			}
		}
	}
	var out [][]any
	for _, g := range order {
		for i, t := range totals {
			var err error
			if g.row[len(by)+i], err = t.result(&g.totals[i]); err != nil {
				return nil, err
			}
		}
		if having != nil {
			f.row = g.row
			if v, err := having.get(f); err != nil {
				return nil, err
			} else if v != true {
				continue
			}
		}
		out = append(out, g.row)
	}
	env.done(len(out), start, "total")
	return out, nil
}

// window is a prepared function over a window.
type window struct {
	n     *aql.Call
	args  []expr
	by    []expr
	order []sorter
	total *counted
	kind  *aql.Field
}

func (sc *scope2) window(n *aql.Call) (*window, error) {
	w := &window{n: n, kind: kindNamed("INT")}
	var err error
	if w.by, err = sc.exprs(n.Over.By); err != nil {
		return nil, err
	}
	outputs := sc.outputs
	sc.outputs = nil
	w.order, err = sc.sorts(n.Over.Order)
	sc.outputs = outputs
	if err != nil {
		return nil, err
	}
	if slices.Contains(aql.Totals, n.Fn) {
		if w.total, err = sc.total(n); err == nil {
			w.kind = w.total.shown()
		}
		return w, err
	}
	if w.args, err = sc.exprs(n.Args); err != nil {
		return nil, err
	}
	switch n.Fn {
	case "LAG", "LEAD":
		values := []expr{w.args[0]}
		if len(w.args) > 2 {
			values = append(values, w.args[2])
		}
		if w.kind, err = alike(values, n.Fn); err != nil {
			return nil, err
		}
		w.args[0] = values[0]
		if len(w.args) > 2 {
			w.args[2] = values[1]
		}
	case "FIRST_VALUE", "LAST_VALUE":
		w.kind = w.args[0].kind
	default:
		if n.Over.Order == nil {
			return nil, fmt.Errorf("%s needs ORDER BY in OVER (...)", n.Fn)
		}
	}
	return w, nil
}

// windows adds the results of functions over windows to each row.
func (env *Env) windows(rows [][]any, base int, ws []*window, up *frame) ([][]any, error) {
	start := time.Now()
	out := make([][]any, len(rows))
	for i, r := range rows {
		out[i] = make([]any, base+len(ws))
		copy(out[i], r)
	}
	f := &frame{up: up}
	for at, w := range ws {
		type item struct {
			row  []any
			keys []any
		}
		parts := map[string][]item{}
		var names []string
		for _, r := range out {
			f.row = r
			var key []byte
			for _, x := range w.by {
				v, err := x.get(f)
				if err != nil {
					return nil, err
				}
				key = appendSame(key, v)
			}
			it := item{row: r, keys: make([]any, len(w.order))}
			for i, s := range w.order {
				var err error
				if it.keys[i], err = s.get(f); err != nil {
					return nil, err
				}
			}
			if _, ok := parts[string(key)]; !ok {
				names = append(names, string(key))
			}
			parts[string(key)] = append(parts[string(key)], it)
		}
		for _, name := range names {
			if err := env.stopped(); err != nil {
				return nil, err
			}
			p := parts[name]
			slices.SortStableFunc(p, func(a, b item) int { return compareKeys(a.keys, b.keys, w.order) })
			in := make([][]any, len(p))
			peers := make([]int, len(p)) // where those equal to each row end
			for i := range p {
				in[i] = p[i].row
			}
			for i := len(p) - 1; i >= 0; i-- {
				if peers[i] = i + 1; i+1 < len(p) && compareKeys(p[i].keys, p[i+1].keys, w.order) == 0 {
					peers[i] = peers[i+1]
				}
			}
			values, err := env.over(w, in, peers, f)
			if err != nil {
				return nil, err
			}
			for i, v := range values {
				in[i][base+at] = v
			}
		}
	}
	env.done(len(rows), start, "work out %s over windows", plural2(len(ws), "function"))
	return out, nil
}

// over works out a function for each row of a window that is in order.
func (env *Env) over(w *window, rows [][]any, peers []int, f *frame) ([]any, error) {
	out := make([]any, len(rows))
	arg := func(i, a int) (any, error) { f.row = rows[i]; return w.args[a].get(f) }
	o := w.n.Over
	// bounds are the rows that a row sees.
	bounds := func(i int) (from, to int) {
		switch {
		case o.Rows:
			from, to = 0, len(rows)
			if o.From != nil {
				from = max(0, min(len(rows), i+*o.From))
			}
			if o.To != nil {
				to = max(from, min(len(rows), i+*o.To+1))
			}
			return from, to
		case o.Order == nil:
			return 0, len(rows)
		}
		return 0, peers[i]
	}
	first, rank := 0, int64(0)
	var running totalOf
	seen := 0
	for i := range rows {
		if i&255 == 0 {
			if err := env.stopped(); err != nil {
				return nil, err
			}
		}
		if i == 0 || peers[i] != peers[i-1] {
			first = i
			rank++
		}
		var err error
		switch w.n.Fn {
		case "ROW_NUMBER":
			out[i] = int64(i + 1)
		case "RANK":
			out[i] = int64(first + 1)
		case "DENSE_RANK":
			out[i] = rank
		case "NTILE":
			v, err := arg(i, 0)
			if err != nil {
				return nil, err
			}
			n, ok := v.(int64)
			if !ok || n < 1 {
				return nil, errors.New("NTILE needs a whole number of at least 1")
			}
			size, more := int64(len(rows))/n, int64(len(rows))%n
			if k := int64(i); k < more*(size+1) {
				out[i] = k/(size+1) + 1
			} else {
				out[i] = more + (k-more*(size+1))/size + 1
			}
		case "LAG", "LEAD":
			by := int64(1)
			if len(w.args) > 1 {
				v, err := arg(i, 1)
				if err != nil {
					return nil, err
				}
				n, ok := v.(int64)
				if !ok {
					return nil, fmt.Errorf("%s needs a whole number of rows", w.n.Fn)
				}
				by = n
			}
			if w.n.Fn == "LAG" {
				by = -by
			}
			if at := int64(i) + by; at >= 0 && at < int64(len(rows)) {
				out[i], err = arg(int(at), 0)
			} else if len(w.args) > 2 {
				out[i], err = arg(i, 2)
			}
		case "FIRST_VALUE", "LAST_VALUE":
			from, to := bounds(i)
			if from < to {
				if w.n.Fn == "LAST_VALUE" {
					from = to - 1
				}
				out[i], err = arg(from, 0)
			}
		default:
			from, to := bounds(i)
			if from > 0 || o.Rows && o.From != nil { // it slides, so start again
				running, seen = totalOf{}, from
			}
			for ; seen < to; seen++ {
				f.row = rows[seen]
				if err := w.total.add(&running, f); err != nil {
					return nil, err
				}
			}
			out[i], err = w.total.result(&running)
		}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
