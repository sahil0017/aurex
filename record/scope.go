package record

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// source is a collection that a FIND reads, under the name it has there.
type source struct {
	name string
	t    *table
	look *lookup
}

// scope finds what the names in a FIND mean. With several sources, every path starts
// with the name of one once clean has been through it.
type scope struct {
	sources []source
	alias   string // of a single source
}

// col is a field of one of the sources, or one reached from it.
type col struct {
	src int
	*path

	// Or a calculation, on the rows of every source, and the fields it needs. With one
	// source, stored does it on a stored record.
	calc   reader[[]Row]
	on     []col
	stored reader[[]byte]
}

func (c col) leaves() []col {
	if c.calc != nil {
		return c.on
	}
	return []col{c}
}

func newScope(tx *engine.Tx, branch string, q *aql.Find) (*scope, error) {
	sc := &scope{alias: q.Alias}
	add := func(collection, alias string) error {
		if tx.Allow != nil {
			if err := tx.Allow(collection); err != nil {
				return err
			}
		}
		t, err := open(tx, branch, collection)
		if err != nil {
			return err
		}
		if alias == "" {
			alias = collection
		}
		if slices.ContainsFunc(sc.sources, func(s source) bool { return s.name == alias }) {
			return fmt.Errorf("%s is read twice; give one of them another name with AS", aql.Name(alias))
		}
		sc.sources = append(sc.sources, source{alias, t, newLookup(t)})
		return nil
	}
	if err := add(q.Collection, q.Alias); err != nil {
		return nil, err
	}
	for _, j := range q.Joins {
		if err := add(j.Collection, j.Alias); err != nil {
			return nil, err
		}
	}
	return sc, nil
}

func (sc *scope) joined() bool { return len(sc.sources) > 1 }

// split finds which source a path starts from, and the path from there.
func (sc *scope) split(name string) (int, string, error) {
	if !sc.joined() {
		if rest, ok := strings.CutPrefix(name, sc.alias+aql.PathSep); ok && sc.alias != "" {
			return 0, rest, nil
		}
		if sc.alias == "" {
			name = sc.sources[0].t.local(name)
		}
		return 0, name, nil
	}
	head, rest, more := strings.Cut(name, aql.PathSep)
	found := -1
	for i, s := range sc.sources {
		if more && s.name == head {
			return i, rest, nil
		}
		if _, ok := s.t.at[head]; !ok {
			continue
		}
		if found >= 0 {
			return 0, "", fmt.Errorf("%s and %s both have a field %s; write which one, as in %[1]s.%[3]s", aql.Name(sc.sources[found].name), aql.Name(s.name), aql.Name(head))
		}
		found = i
	}
	if found < 0 {
		return 0, "", fmt.Errorf("none of the collections joined has the name or a field %s", aql.Name(head))
	}
	return found, name, nil
}

// local leaves out the name of the collection before one of its own fields, as in
// customers.id, unless it has a field called that.
func (t *table) local(path string) string {
	head, rest, more := strings.Cut(path, aql.PathSep)
	if _, field := t.at[head]; more && !field && head == t.Name {
		return rest
	}
	return path
}

func (t *table) localAll(path string) (string, error) {
	if aql.IsCalc(path) {
		return aql.MapLeaves(path, t.localAll)
	}
	return t.local(path), nil
}

// clean rewrites a path or total so that it has one form.
func (sc *scope) clean(name string) (string, error) {
	if aql.IsCalc(name) {
		return aql.MapLeaves(name, sc.clean)
	}
	if fn, of, ok := aql.SplitAggregate(name); ok {
		if of == "" {
			return name, nil
		}
		of, err := sc.clean(of)
		return aql.Aggregate(fn, of), err
	}
	i, rest, err := sc.split(name)
	if err == nil && sc.joined() {
		rest = sc.sources[i].name + aql.PathSep + rest
	}
	return rest, err
}

func (sc *scope) cleanExpr(e aql.Expr) error {
	if e == nil {
		return nil
	}
	return e.Walk(func(c *aql.Comparison) (err error) {
		if c.Field, err = sc.clean(c.Field); err == nil && c.Other != "" {
			c.Other, err = sc.clean(c.Other)
		}
		return err
	})
}

// resolve finds the field at the end of a clean path.
func (sc *scope) resolve(name string) (*aql.Field, error) {
	if aql.IsCalc(name) {
		return typed(name, sc.resolve)
	}
	i, rest := sc.at(name)
	return sc.sources[i].t.resolve(rest)
}

// at is split for a clean path.
func (sc *scope) at(name string) (int, string) {
	if !sc.joined() {
		return 0, name
	}
	head, rest, _ := strings.Cut(name, aql.PathSep)
	return slices.IndexFunc(sc.sources, func(s source) bool { return s.name == head }), rest
}

func (sc *scope) col(name string) (c col, err error) {
	if !aql.IsCalc(name) {
		i, rest := sc.at(name)
		p, err := sc.sources[i].look.path(rest)
		return col{src: i, path: p}, err
	}
	if c.calc, err = calculate(name, sc.resolve, func(leaf string) (reader[[]Row], error) {
		x, err := sc.col(leaf)
		c.on = append(c.on, x)
		return x.of, err
	}); err == nil && !sc.joined() {
		c.stored, err = sc.sources[0].look.reader(name)
	}
	return c, err
}

// tidy makes every name in a FIND clean, writes out the fields that * stands for, and
// returns what to call the results.
func (sc *scope) tidy(q *aql.Find) (names []string, err error) {
	most := len(q.Fields)
	if most == 0 {
		most = len(sc.sources[0].t.Fields)
	}
	fields, as := make([]string, 0, most), make([]string, 0, most) // as written
	add := func(f, name string) {
		fields, as = append(fields, f), append(as, name)
	}
	every := func(s source) {
		for _, f := range s.t.Fields {
			if sc.joined() {
				add(s.name+aql.PathSep+f.Name, "")
			} else {
				add(f.Name, "")
			}
		}
	}
	for i, f := range q.Fields {
		if alias, ok := strings.CutSuffix(f, aql.PathSep+aql.PathSep); ok {
			at := slices.IndexFunc(sc.sources, func(s source) bool { return s.name == alias })
			if at < 0 {
				return nil, fmt.Errorf("nothing here is called %s", aql.Name(alias))
			}
			every(sc.sources[at])
			continue
		}
		name := ""
		if q.As != nil {
			name = q.As[i]
		}
		add(f, name)
	}
	if len(q.Fields) == 0 && !grouped(*q) {
		for _, s := range sc.sources {
			every(s)
		}
	}
	last := func(f string) string { return f[strings.LastIndex(f, aql.PathSep)+1:] }
	var uses map[string]int
	if q.Short {
		uses = map[string]int{}
	}
	for i, f := range fields {
		if _, _, total := aql.SplitAggregate(f); q.Short && !total && !aql.IsCalc(f) && as[i] == "" {
			uses[last(f)]++
		}
	}
	names = make([]string, 0, len(fields))
	for i, f := range fields {
		_, _, total := aql.SplitAggregate(f)
		switch {
		case as[i] != "":
			names = append(names, as[i])
		case total, aql.IsCalc(f):
			names = append(names, aql.PathName(f))
		case q.Short && uses[last(f)] == 1:
			names = append(names, last(f))
		default:
			names = append(names, strings.ReplaceAll(f, aql.PathSep, "."))
		}
	}
	q.Fields = fields
	clean := func(list []string) {
		for i, f := range list {
			if err == nil {
				list[i], err = sc.clean(f)
			}
		}
	}
	clean(q.Fields)
	q.GroupBy = slices.Clone(q.GroupBy)
	clean(q.GroupBy)
	q.Order = slices.Clone(q.Order)
	for i := range q.Order {
		if err == nil {
			q.Order[i].By, err = sc.clean(q.Order[i].By)
		}
	}
	if err == nil {
		err = sc.cleanExpr(q.Where)
	}
	if err == nil {
		err = sc.cleanExpr(q.Having)
	}
	for _, j := range q.Joins {
		if err == nil {
			err = sc.cleanExpr(j.On)
		}
	}
	return names, err
}
