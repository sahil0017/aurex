package record

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// Triggers run for each record that a statement writes: those BEFORE it can change or
// refuse the record, and those AFTER, once the whole statement is done and checked, can
// write others. They are part of the same transaction. Merging a branch runs none, since
// what they did on the branch is merged with the rest.

// Trigger is one as kept with its collection.
type Trigger struct {
	Name   string
	Before bool     `json:",omitempty"`
	On     []string // INSERT, UPDATE, DELETE
	Of     []string `json:",omitempty"`
	When   string   `json:",omitempty"`
	Do     string
}

// Text is the trigger as it would be written after its name.
func (x Trigger) Text(collection string) string {
	b := &strings.Builder{}
	b.WriteString(map[bool]string{true: "BEFORE ", false: "AFTER "}[x.Before])
	for i, on := range x.On {
		if i > 0 {
			b.WriteString(" OR ")
		}
		b.WriteString(on)
		if on == "UPDATE" && x.Of != nil {
			names := make([]string, len(x.Of))
			for i, f := range x.Of {
				names[i] = aql.Name(f)
			}
			b.WriteString(" OF " + strings.Join(names, ", "))
		}
	}
	b.WriteString(" ON " + aql.Name(collection))
	if x.When != "" {
		b.WriteString(" WHEN (" + x.When + ")")
	}
	return b.String() + " BEGIN " + x.Do + " END"
}

type trigger struct {
	Trigger
	when aql.Node
	do   []aql.Statement
	err  error
}

func newTriggers(xs []Trigger) (out []trigger) {
	for _, x := range xs {
		y := trigger{Trigger: x}
		if x.When != "" {
			y.when, y.err = aql.ReadNode(x.When)
		}
		if y.err == nil {
			y.do, y.err = aql.ReadTrigger(x.Do, x.Before)
		}
		out = append(out, y)
	}
	return out
}

// firing is what NEW and OLD mean while a trigger runs.
type firing struct {
	t        *table
	x        *trigger
	old, new Row
}

// field reads NEW.name or OLD.name, or returns nil if path is neither. It is the same for
// the whole run, so conditions on it can use an index.
func (f *firing) field(path []string) (*expr, error) {
	var r Row
	switch {
	case strings.EqualFold(path[0], "NEW"):
		if slices.Equal(f.x.On, []string{"DELETE"}) {
			return nil, errors.New("a trigger on DELETE has no NEW, only OLD")
		}
		r = f.new
	case strings.EqualFold(path[0], "OLD"):
		if slices.Equal(f.x.On, []string{"INSERT"}) {
			return nil, errors.New("a trigger on INSERT has no OLD, only NEW")
		}
		r = f.old
	default:
		return nil, nil
	}
	k, err := f.t.field(path[1])
	if err != nil {
		return nil, err
	}
	var v any
	if r != nil {
		v = r[f.t.at[path[1]]].V
	}
	return &expr{kind: k, lit: true, get: func(*frame) (any, error) { return v, nil }}, nil
}

// fireBefore runs the triggers that may change r before it is written.
func (t *table) fireBefore(event string, old, r Row) (err error) {
	for i := range r {
		if r[i], err = coerce(&t.Fields[i], r[i]); err != nil {
			return err
		}
	}
	return t.fire(true, event, old, r)
}

// maxWithin is how many triggers may set each other off in a row.
const maxWithin = 32

func (t *table) fire(before bool, event string, old, new Row) error {
	for i := range t.fires {
		x := &t.fires[i]
		if x.Before != before || !slices.Contains(x.On, event) {
			continue
		}
		if event == "UPDATE" && x.Of != nil && !slices.ContainsFunc(x.Of, func(f string) bool { at := t.at[f]; return !same(old[at], new[at]) }) {
			continue
		}
		if err := t.runTrigger(x, old, new); err != nil {
			return fmt.Errorf("trigger %s: %w", aql.Name(x.Name), err)
		}
	}
	return nil
}

func (t *table) runTrigger(x *trigger, old, new Row) error {
	if x.err != nil {
		return x.err
	}
	tx := t.tx
	if tx.Nested >= maxWithin {
		return fmt.Errorf("triggers have set each other off %d times in a row; add a WHEN that ends it", maxWithin)
	}
	// What a trigger does is decided by who made it, not by who set it off.
	allow := tx.Allow
	tx.Allow = nil
	tx.Nested++
	defer func() { tx.Allow = allow; tx.Nested-- }()

	env := Env{Tx: tx, Branch: t.branch, Now: now(tx), firing: &firing{t, x, old, new}}
	if err := env.stopped(); err != nil {
		return err
	}
	calc := func(n aql.Node) (any, error) {
		e, err := env.alone().expr(n)
		if err != nil {
			return nil, err
		}
		return e.get(&frame{})
	}
	if x.when != nil {
		if v, err := calc(x.when); err != nil || v != true {
			return err
		}
	}
	for _, st := range x.do {
		var refs []aql.RecordRef
		var err error
		switch st := st.(type) {
		case aql.SetNew:
			var v any
			if v, err = calc(st.Value); err == nil {
				at := t.at[st.Field]
				new[at], err = coerceTo(&t.Fields[at], v)
			}
		case aql.Query:
			_, _, err = RunQuery(env, &st)
		case aql.Insert:
			_, err = Insert(tx, t.branch, st)
		case aql.InsertQuery:
			_, err = InsertQuery(env, st)
		case aql.Update:
			refs, err = Update(tx, t.branch, st)
		case aql.UpdateQuery:
			refs, err = UpdateQuery(env, st)
		case aql.Remove, aql.RemoveQuery:
			var r *Removed
			if q, ok := st.(aql.RemoveQuery); ok {
				r, err = RemoveQuery(env, q)
			} else {
				r, err = Remove(tx, t.branch, st.(aql.Remove))
			}
			if err == nil {
				refs = r.Changed
			}
		}
		if err != nil {
			return err
		}
		if refs != nil {
			if tx.Memo == nil {
				tx.Memo = map[string]any{}
			}
			was, _ := tx.Memo[touched].([]aql.RecordRef)
			tx.Memo[touched] = append(was, refs...)
		}
	}
	return nil
}

const touched = "changed by triggers" // no collection has a name like this in Memo

// Touched returns the records that triggers have changed or removed since it was last
// called.
func Touched(tx *engine.Tx) []aql.RecordRef {
	refs, _ := tx.Memo[touched].([]aql.RecordRef)
	delete(tx.Memo, touched)
	return refs
}

// alone is a scope without sources.
func (env *Env) alone() *scope2 {
	return &scope2{env: env, outer: new([]use), uses: map[*input]bool{}}
}

// check finds mistakes in a trigger without running it.
func (t *table) checkTrigger(x *trigger) error {
	if x.err != nil {
		return x.err
	}
	env := Env{Tx: t.tx, Branch: Main, Now: now(t.tx), firing: &firing{t: t, x: x}}
	for _, f := range x.Of {
		if _, err := t.field(f); err != nil {
			return err
		}
	}
	if x.when != nil {
		e, err := env.alone().expr(x.when)
		if err != nil {
			return err
		}
		if e.kind.Type != "BOOL" {
			return fmt.Errorf("%s is not a condition", x.When)
		}
	}
	// writes checks the fields that a statement writes, and prepares what it reads.
	writes := func(collection string, names []string, q *aql.Query, changes bool) error {
		o, err := open(t.tx, Main, collection)
		if err != nil {
			return err
		}
		for _, n := range names {
			f, err := o.field(n)
			if err != nil {
				return err
			}
			if changes && f.PrimaryKey {
				return fmt.Errorf("the primary key %s cannot be changed", aql.Name(n))
			}
		}
		if q == nil {
			return nil
		}
		p, err := env.prepare(q, nil, nil)
		if err == nil && names != nil && len(p.names) != len(names) {
			err = fmt.Errorf("%d fields are named and the query returns %d", len(names), len(p.names))
		}
		return err
	}
	of := func(collection string, where aql.Node, values []aql.Node) *aql.Query {
		s := &aql.Select{From: &aql.Source{Name: collection}, Where: where}
		for _, v := range values {
			s.Items = append(s.Items, aql.Item{X: v})
		}
		if values == nil {
			s.Items = []aql.Item{{Star: true}}
		}
		return &aql.Query{Select: s}
	}
	for _, st := range x.do {
		var err error
		switch st := st.(type) {
		case aql.SetNew:
			var f *aql.Field
			if f, err = t.field(st.Field); err != nil {
				return err
			}
			if slices.Contains(x.On, "DELETE") {
				return errors.New("a record being removed cannot be changed")
			}
			if f.PrimaryKey && slices.Contains(x.On, "UPDATE") {
				return fmt.Errorf("the primary key %s cannot be changed", aql.Name(st.Field))
			}
			_, err = env.alone().expr(st.Value)
		case aql.Query:
			_, err = env.prepare(&st, nil, nil)
		case aql.Insert:
			for _, r := range st.Rows {
				var names []string
				for _, n := range r {
					names = append(names, n.Name)
				}
				if err = writes(st.Collection, names, nil, false); err != nil {
					break
				}
			}
		case aql.InsertQuery:
			if err = writes(st.Collection, st.Names, st.Query, false); err != nil {
				return err
			}
			for _, r := range st.Rows {
				if _, err = env.alone().exprs(r); err != nil {
					break
				}
			}
		case aql.UpdateQuery:
			err = writes(st.Collection, st.Names, of(st.Collection, st.Where, st.Values), true)
		case aql.RemoveQuery:
			err = writes(st.Collection, nil, of(st.Collection, st.Where, nil), false)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// checkTriggers refuses a change of definitions that would leave a trigger broken.
func checkTriggers(tx *engine.Tx) error {
	all, err := List(tx)
	if err != nil {
		return err
	}
	for _, s := range all {
		if s.Triggers == nil {
			continue
		}
		t, err := open(tx, Main, s.Name)
		if err != nil {
			return err
		}
		for i := range t.fires {
			if err := t.checkTrigger(&t.fires[i]); err != nil {
				return fmt.Errorf("trigger %s on %s would no longer work: %v", aql.Name(t.fires[i].Name), aql.Name(s.Name), err)
			}
		}
	}
	return nil
}

// findTrigger returns the collection that has a trigger of a name, which only one can.
func findTrigger(tx *engine.Tx, name string) (s Schema, at int, err error) {
	all, err := List(tx)
	for _, s := range all {
		if i := slices.IndexFunc(s.Triggers, func(x Trigger) bool { return x.Name == name }); i >= 0 {
			return s, i, err
		}
	}
	return Schema{}, -1, err
}

func CreateTrigger(tx *engine.Tx, q aql.CreateTrigger) error {
	t, err := open(tx, Main, q.Collection)
	if err != nil {
		return err
	}
	x := Trigger{Name: q.Name, Before: q.Before, On: q.On, Of: q.Of, When: q.When, Do: q.Do}
	s := t.Schema
	s.Triggers = slices.Clone(s.Triggers)
	has, at, err := findTrigger(tx, q.Name)
	switch {
	case err != nil:
		return err
	case at < 0:
		s.Triggers = append(s.Triggers, x)
	case !q.Replace:
		return fmt.Errorf("trigger %s already exists; use CREATE OR REPLACE TRIGGER", aql.Name(q.Name))
	case has.Name != q.Collection:
		return fmt.Errorf("trigger %s is on %s; drop it first", aql.Name(q.Name), aql.Name(has.Name))
	default:
		s.Triggers[at] = x
	}
	made := newTriggers([]Trigger{x})
	if err := t.checkTrigger(&made[0]); err != nil {
		return err
	}
	return saveSchema(tx, s)
}

// DropTrigger reports whether there was one.
func DropTrigger(tx *engine.Tx, q aql.DropTrigger) (bool, error) {
	s, at, err := findTrigger(tx, q.Name)
	if err != nil {
		return false, err
	}
	if at < 0 || q.Collection != "" && q.Collection != s.Name {
		if q.IfExists {
			return false, nil
		}
		return false, fmt.Errorf("there is no trigger %s", aql.Name(q.Name))
	}
	if s.Triggers = slices.Delete(s.Triggers, at, at+1); len(s.Triggers) == 0 {
		s.Triggers = nil
	}
	return true, saveSchema(tx, s)
}
