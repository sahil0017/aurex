package record

import (
	"fmt"
	"slices"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// rules are what DEFAULT and CHECK say about a collection.
type rules struct {
	defaults map[int]rule // by field
	checks   []rule
	err      error
}

type rule struct {
	text  string
	node  aql.Node
	x     expr // which depends on nothing that changes, apart from the time
	timed bool
}

// now is the time in rules, as given to the transaction.
func now(tx *engine.Tx) time.Time {
	if tx != nil && !tx.Now.IsZero() {
		return tx.Now
	}
	return time.Now()
}

func newRules(m *meta) *rules {
	r := &rules{defaults: map[int]rule{}}
	for i := range m.Fields {
		if f := &m.Fields[i]; f.Default != "" {
			x, err := r.read(f.Default, nil)
			if err == nil && x.x.lit {
				_, err = coerceTo(f, must(x.x.get))
			}
			if err != nil {
				r.err = fmt.Errorf("DEFAULT of %s: %w", aql.Name(f.Name), err)
			}
			r.defaults[i] = x
		}
	}
	for _, c := range m.Checks {
		x, err := r.read(c, m)
		if err == nil && x.x.kind.Type != "BOOL" {
			err = fmt.Errorf("%s is not a condition", c)
		}
		if err != nil {
			r.err = fmt.Errorf("CHECK (%s): %w", c, err)
		}
		r.checks = append(r.checks, x)
	}
	if len(r.defaults) == 0 && r.checks == nil {
		return nil
	}
	return r
}

func (r *rules) valid() error {
	if r == nil {
		return nil
	}
	return r.err
}

func (r *rules) read(text string, m *meta) (rule, error) {
	out := rule{text: text}
	var err error
	if out.node, err = aql.ReadNode(text); err != nil {
		return out, err
	}
	aql.Each(out.node, func(n aql.Node) bool {
		switch n := n.(type) {
		case *aql.One, *aql.Exists:
			err = fmt.Errorf("queries cannot be used here")
		case *aql.In:
			if n.Query != nil {
				err = fmt.Errorf("queries cannot be used here")
			}
		case *aql.Call:
			out.timed = out.timed || n.Fn == "NOW"
		}
		return err == nil
	})
	if err != nil {
		return out, err
	}
	out.x, err = ruleExpr(out.node, m, time.Time{})
	return out, err
}

// ruleExpr prepares an expression on the values of one record, in the order of its fields.
func ruleExpr(n aql.Node, m *meta, at time.Time) (expr, error) {
	sc := &scope2{env: &Env{Now: at}, outer: new([]use), uses: map[*input]bool{}}
	if m != nil {
		in := &input{name: m.Name}
		for i := range m.Fields {
			in.cols = append(in.cols, &column{name: m.Fields[i].Name, kind: &m.Fields[i], at: i})
		}
		sc.inputs = []*input{in}
	}
	return sc.expr(n)
}

func (x rule) get(m *meta, row []any, at time.Time) (any, error) {
	e := x.x
	if x.timed {
		var err error
		if e, err = ruleExpr(x.node, m, at); err != nil {
			return nil, err
		}
	}
	return e.get(&frame{row: row})
}

func coerceTo(f *aql.Field, v any) (aql.Value, error) {
	w, err := fit(f, aql.Value{V: v})
	if err != nil {
		return w, err
	}
	return coerce(f, w)
}

// fill gives a new record the defaults of fields that it does not name.
func (r *rules) fill(t *table, given []aql.Named, row Row) error {
	if r.err != nil {
		return r.err
	}
	for i, d := range r.defaults {
		if slices.ContainsFunc(given, func(n aql.Named) bool { return n.Name == t.Fields[i].Name }) {
			continue
		}
		v, err := d.get(nil, nil, now(t.tx))
		if err == nil {
			row[i], err = coerceTo(&t.Fields[i], v)
		}
		if err != nil {
			return fmt.Errorf("DEFAULT of %s: %w", aql.Name(t.Fields[i].Name), err)
		}
	}
	return nil
}

// check refuses a record for which a condition is false. As in SQL, one that is not known
// because a value is missing does no harm.
func (r *rules) check(m *meta, row Row) error {
	if r.err != nil {
		return r.err
	}
	if r.checks == nil {
		return nil
	}
	values := make([]any, len(row))
	for i, v := range row {
		values[i] = v.V
	}
	for _, c := range r.checks {
		v, err := c.get(m, values, time.Now())
		if err != nil {
			return fmt.Errorf("CHECK (%s): %w", c.text, err)
		}
		if v == false {
			return fmt.Errorf("%s fails CHECK (%s)", m.ref(row), c.text)
		}
	}
	return nil
}

// mentions reports whether a CHECK uses a field.
func (r *rules) mentions(field string) (text string, ok bool) {
	if r == nil {
		return "", false
	}
	for _, c := range r.checks {
		aql.Each(c.node, func(n aql.Node) bool {
			if x, is := n.(*aql.Col); is && slices.Contains(x.Path, field) {
				text, ok = c.text, true
			}
			return true
		})
	}
	return text, ok
}

// Later reports whether any collection has something that an earlier AUREX would ignore.
func Later(tx *engine.Tx) (bool, error) {
	if vs, err := Views(tx); err != nil || len(vs) > 0 {
		return len(vs) > 0, err
	}
	all, err := List(tx)
	return slices.ContainsFunc(all, func(s Schema) bool {
		return s.Checks != nil || s.Key != nil || s.Triggers != nil || slices.ContainsFunc(s.Fields, func(f aql.Field) bool { return f.Default != "" })
	}), err
}

// InsertQuery adds records whose values are calculated, or found by a query.
func InsertQuery(env Env, q aql.InsertQuery) (int, error) {
	var rows [][]any
	if q.Query != nil {
		names, found, err := RunQuery(env, q.Query)
		if err != nil {
			return 0, err
		}
		if len(names) != len(q.Names) {
			return 0, fmt.Errorf("%d fields are named and the query returns %d", len(q.Names), len(names))
		}
		rows = found
	}
	for _, in := range q.Rows {
		sc := &scope2{env: &env, outer: new([]use), uses: map[*input]bool{}}
		row := make([]any, len(in))
		for i, n := range in {
			x, err := sc.expr(n)
			if err == nil {
				row[i], err = x.get(&frame{})
			}
			if err != nil {
				return 0, err
			}
		}
		rows = append(rows, row)
	}
	t, err := open(env.Tx, env.Branch, q.Collection)
	if err != nil {
		return 0, err
	}
	fields := make([]*aql.Field, len(q.Names))
	for i, n := range q.Names {
		if fields[i], err = t.field(n); err != nil {
			return 0, err
		}
	}
	st := aql.Insert{Collection: q.Collection}
	for _, r := range rows {
		row := make([]aql.Named, len(r))
		for i, v := range r {
			w, err := coerceTo(fields[i], v)
			if err != nil {
				return 0, err
			}
			row[i] = aql.Named{Name: q.Names[i], Value: w}
		}
		st.Rows = append(st.Rows, row)
	}
	return Insert(env.Tx, env.Branch, st)
}

// pick finds the records that a condition is true for, with calculated values for each.
func (env Env) pick(collection string, values []aql.Node, where aql.Node) (t *table, rows []Row, out [][]any, err error) {
	if t, err = open(env.Tx, env.Branch, collection); err != nil {
		return nil, nil, nil, err
	}
	s := &aql.Select{From: &aql.Source{Name: collection}, Where: where}
	for _, at := range t.pks {
		s.Items = append(s.Items, aql.Item{X: &aql.Col{Path: []string{collection, t.Fields[at].Name}}})
	}
	for _, v := range values {
		s.Items = append(s.Items, aql.Item{X: v})
	}
	_, found, err := RunQuery(env, &aql.Query{Select: s})
	if err != nil {
		return nil, nil, nil, err
	}
	for _, r := range found {
		key := make([]aql.Value, len(t.pks))
		for i := range key {
			key[i].V = r[i]
		}
		b, err := t.c.Look(t.keyFrom(key))
		if err != nil {
			return nil, nil, nil, err
		}
		row, err := t.decode(b)
		if err != nil {
			return nil, nil, nil, err
		}
		rows, out = append(rows, row), append(out, r[len(key):])
	}
	return t, rows, out, nil
}

func UpdateQuery(env Env, q aql.UpdateQuery) ([]aql.RecordRef, error) {
	t, rows, values, err := env.pick(q.Collection, q.Values, q.Where)
	if err != nil {
		return nil, err
	}
	at := make([]int, len(q.Names))
	for i, n := range q.Names {
		f, err := t.field(n)
		if err != nil {
			return nil, err
		}
		if f.PrimaryKey {
			return nil, fmt.Errorf("the primary key %s cannot be changed; insert a new record", aql.Name(n))
		}
		at[i] = t.at[n]
	}
	return t.change(rows, func(i int, _, r Row) (err error) {
		for j, v := range values[i] {
			if r[at[j]], err = coerceTo(&t.Fields[at[j]], v); err != nil {
				return err
			}
		}
		return nil
	})
}

func RemoveQuery(env Env, q aql.RemoveQuery) (*Removed, error) {
	t, rows, _, err := env.pick(q.Collection, nil, q.Where)
	if err != nil {
		return nil, err
	}
	return t.remove(rows)
}
