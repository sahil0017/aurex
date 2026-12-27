// Package record stores typed records in collections with a fixed schema,
// references between them, and secondary indexes.
package record

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

const prefix = "rec/"

type Schema struct {
	Name    string
	Fields  []aql.Field
	Indexes []Index `json:",omitempty"`
}

// Index orders records by some fields. Its entries are the encoded fields and the
// primary key, holding the primary key.
type Index struct {
	Name   string
	Fields []string
	Unique bool
	// Reference marks an index made for a REFERENCES field, which cannot be dropped.
	Reference bool
}

func (s *Schema) index(name string) *Index {
	for i := range s.Indexes {
		if s.Indexes[i].Name == name {
			return &s.Indexes[i]
		}
	}
	return nil
}

func refIndex(field string) string { return field + " reference" }

func (s *Schema) indexName(x *Index) string { return "idx/" + s.Name + "\x00" + x.Name }

func (s *Schema) field(name string) (*aql.Field, error) {
	for i := range s.Fields {
		if s.Fields[i].Name == name {
			return &s.Fields[i], nil
		}
	}
	return nil, fmt.Errorf("collection %s has no field %s", aql.Name(s.Name), aql.Name(name))
}

// meta is a schema with what is worked out from it. It is shared, so it must never
// be modified.
type meta struct {
	Schema
	at      map[string]int // field positions
	pk      int
	kinds   []fieldKind
	first   int      // where a stored record's values start
	records string   // the collection holding the records
	entries []string // and those holding each index
	columns [][]int  // the positions of each index's fields
}

func newMeta(s Schema) *meta {
	m := &meta{Schema: s, at: map[string]int{}, first: 1 + (len(s.Fields)+7)/8, records: prefix + s.Name}
	for i := range s.Fields {
		f := &s.Fields[i]
		m.at[f.Name] = i
		m.kinds = append(m.kinds, kindOf(f))
		if f.PrimaryKey {
			m.pk = i
		}
	}
	for i := range s.Indexes {
		x := &s.Indexes[i]
		m.entries = append(m.entries, s.indexName(x))
		m.columns = append(m.columns, m.positions(x))
	}
	return m
}

func (m *meta) positions(x *Index) (out []int) {
	for _, f := range x.Fields {
		out = append(out, m.at[f])
	}
	return out
}

func (m *meta) primary() *aql.Field { return &m.Fields[m.pk] }

var metas kv.Cache[meta]

func parseMeta(b []byte) (*meta, error) {
	var s Schema
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return newMeta(s), nil
}

// table is a collection opened in a transaction.
type table struct {
	*meta
	tx      *engine.Tx
	c       *engine.Collection
	indexed []*engine.Collection // by index, once used
}

// open remembers tables in the transaction. saveSchema and Drop forget them.
func open(tx *engine.Tx, name string) (*table, error) {
	if t, ok := tx.Memo[prefix+name].(*table); ok {
		return t, nil
	}
	m, err := findMeta(tx, name)
	if err != nil {
		return nil, err
	}
	c, err := tx.Collection(m.records)
	if err != nil {
		return nil, err
	}
	t := &table{meta: m, tx: tx, c: c}
	if tx.Memo == nil {
		tx.Memo = map[string]any{}
	}
	tx.Memo[m.records] = t
	return t, nil
}

// findMeta reads a schema. Every change to one also creates or drops a collection, for
// the records or an index, so schemas can be shared for as long as those stay the same.
func findMeta(tx *engine.Tx, name string) (*meta, error) {
	shared := tx.Shared()
	if shared != nil {
		if m, ok := shared.Load(name); ok {
			return m.(*meta), nil
		}
	}
	m, err := metas.Get(tx, kv.Schemas, name, parseMeta)
	if err == nil && m == nil {
		err = fmt.Errorf("collection %s does not exist", aql.Name(name))
	}
	if err == nil && shared != nil {
		shared.Store(strings.Clone(name), m)
	}
	return m, err
}

// saveSchema must be part of a change that creates or drops a collection.
func saveSchema(tx *engine.Tx, s Schema) error {
	clear(tx.Memo)
	return kv.Put(tx, kv.Schemas, s.Name, s)
}

// entriesOf returns the collection holding the entries of index i.
func (t *table) entriesOf(i int) (*engine.Collection, error) {
	if t.indexed == nil {
		t.indexed = make([]*engine.Collection, len(t.entries))
	}
	if t.indexed[i] == nil {
		c, err := t.tx.Collection(t.entries[i])
		if err != nil {
			return nil, err
		}
		t.indexed[i] = c
	}
	return t.indexed[i], nil
}

// follow opens the collection a field refers to.
func (t *table) follow(f *aql.Field) (*table, error) {
	if f.References == t.Name {
		return t, nil
	}
	return open(t.tx, f.References)
}

// resolve finds the field at the end of a path such as customer.region.name.
func (t *table) resolve(path string) (*aql.Field, error) {
	head, rest, more := strings.Cut(path, aql.PathSep)
	f, err := t.field(head)
	if err != nil || !more {
		return f, err
	}
	if f.References == "" {
		return nil, fmt.Errorf("%s in %s does not refer to another collection, so %s cannot be followed", aql.Name(head), aql.Name(t.Name), aql.PathName(path))
	}
	o, err := t.follow(f)
	if err != nil {
		return nil, err
	}
	return o.resolve(rest)
}

func Create(tx *engine.Tx, q aql.CreateCollection) error {
	if _, ok, err := kv.Get[Schema](tx, kv.Schemas, q.Name); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("collection %s already exists", aql.Name(q.Name))
	}
	s := Schema{Name: q.Name, Fields: q.Fields}
	keys, seen := 0, map[string]bool{}
	for _, f := range q.Fields {
		if seen[f.Name] {
			return fmt.Errorf("field %s is defined twice", aql.Name(f.Name))
		}
		seen[f.Name] = true
		if f.PrimaryKey {
			keys++
			if f.Type == "FLOAT" || f.Type == "BOOL" {
				return fmt.Errorf("a %s field cannot be the primary key", f.Type)
			}
		}
	}
	if keys != 1 {
		return errors.New("a collection needs exactly one PRIMARY KEY field")
	}
	for _, f := range q.Fields {
		if f.References == "" {
			continue
		}
		target := newMeta(s)
		if f.References != q.Name {
			t, err := open(tx, f.References)
			if err != nil {
				return fmt.Errorf("field %s: %w", aql.Name(f.Name), err)
			}
			target = t.meta
		}
		if k := target.primary(); k.Type != f.Type {
			return fmt.Errorf("field %s is %s but the primary key of %s is %s", aql.Name(f.Name), f.Type, aql.Name(target.Name), k.Type)
		}
		if f.OnRemove == "SET NULL" && (f.NotNull || f.PrimaryKey) {
			return fmt.Errorf("field %s cannot be both required and SET NULL", aql.Name(f.Name))
		}
		s.Indexes = append(s.Indexes, Index{Name: refIndex(f.Name), Fields: []string{f.Name}, Reference: true})
	}
	if _, err := tx.CreateCollection(prefix + q.Name); err != nil {
		return err
	}
	for i := range s.Indexes {
		if _, err := tx.CreateCollection(s.indexName(&s.Indexes[i])); err != nil {
			return err
		}
	}
	return saveSchema(tx, s)
}

func Drop(tx *engine.Tx, name string) error {
	t, err := open(tx, name)
	if err != nil {
		return err
	}
	refs, err := referrers(tx, name)
	if err != nil {
		return err
	}
	for _, r := range refs {
		if r.t.Name != name {
			return fmt.Errorf("%s.%s refers to %s; drop %[1]s first", aql.Name(r.t.Name), aql.Name(r.f.Name), aql.Name(name))
		}
	}
	c, err := tx.Collection(kv.Schemas)
	if err != nil {
		return err
	}
	if err := c.Delete([]byte(name)); err != nil {
		return err
	}
	clear(tx.Memo)
	for i := range t.Indexes {
		if err := tx.DropCollection(t.indexName(&t.Indexes[i])); err != nil {
			return err
		}
	}
	return tx.DropCollection(prefix + name)
}

func CreateIndex(tx *engine.Tx, q aql.CreateIndex) error {
	t, err := open(tx, q.Collection)
	if err != nil {
		return err
	}
	if t.index(q.Name) != nil {
		return fmt.Errorf("%s already has an index named %s", aql.Name(t.Name), aql.Name(q.Name))
	}
	for i, f := range q.Fields {
		if _, err := t.field(f); err != nil {
			return err
		}
		if slices.Contains(q.Fields[:i], f) {
			return fmt.Errorf("field %s is given twice", aql.Name(f))
		}
	}
	x := Index{Name: q.Name, Fields: q.Fields, Unique: q.Unique}
	c, err := tx.CreateCollection(t.indexName(&x))
	if err != nil {
		return err
	}
	var rows []Row
	columns := t.positions(&x)
	err = t.c.Each(nil, nil, func(k, b []byte) error {
		r, err := t.decode(b)
		if err != nil {
			return err
		}
		if x.Unique {
			rows = append(rows, r)
		}
		return addEntry(c, &x, columns, r, k)
	})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := t.checkUnique(c, &x, columns, r); err != nil {
			return err
		}
	}
	s := t.Schema
	s.Indexes = append(slices.Clone(s.Indexes), x)
	return saveSchema(tx, s)
}

func DropIndex(tx *engine.Tx, q aql.DropIndex) error {
	t, err := open(tx, q.Collection)
	if err != nil {
		return err
	}
	x := t.index(q.Name)
	if x == nil {
		return fmt.Errorf("%s has no index named %s", aql.Name(t.Name), aql.Name(q.Name))
	}
	if x.Reference {
		return errors.New("this index supports a reference and cannot be dropped")
	}
	if err := tx.DropCollection(t.indexName(x)); err != nil {
		return err
	}
	s := t.Schema
	s.Indexes = slices.DeleteFunc(slices.Clone(s.Indexes), func(i Index) bool { return i.Name == q.Name })
	return saveSchema(tx, s)
}

func List(tx *engine.Tx) (out []Schema, err error) {
	err = kv.Scan(tx, kv.Schemas, "", func(_ string, s Schema) error { out = append(out, s); return nil })
	return out, err
}

var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// timestampFormat has a fixed width, so text order is time order.
const timestampFormat = "2006-01-02T15:04:05.000000000Z"

// coerce converts a literal to a field's stored form.
func coerce(f *aql.Field, v aql.Value) (aql.Value, error) {
	switch x := v.V.(type) {
	case nil:
		return v, nil
	case int64:
		if f.Type == "INT" {
			return v, nil
		}
		if f.Type == "FLOAT" {
			return aql.Value{V: float64(x)}, nil
		}
	case float64:
		if f.Type == "FLOAT" {
			return v, nil
		}
	case bool:
		if f.Type == "BOOL" {
			return v, nil
		}
	case string:
		switch f.Type {
		case "TEXT":
			return v, nil
		case "UUID":
			if x = strings.ToLower(x); uuid.MatchString(x) {
				return aql.Value{V: x}, nil
			}
		case "TIMESTAMP":
			t, err := aql.ParseTime(x)
			if err != nil {
				return v, fmt.Errorf("field %s: %w", aql.Name(f.Name), err)
			}
			return aql.Value{V: t.Format(timestampFormat)}, nil
		}
	}
	return v, fmt.Errorf("field %s is %s and cannot hold %s", aql.Name(f.Name), f.Type, v)
}

// arrange puts named values in the order of the fields.
func (m *meta) arrange(in []aql.Named) (Row, error) {
	r := make(Row, len(m.Fields))
	for i, n := range in {
		if i >= len(m.Fields) || m.Fields[i].Name != n.Name { // they are often in order already
			var ok bool
			if i, ok = m.at[n.Name]; !ok {
				_, err := m.field(n.Name)
				return nil, err
			}
		}
		r[i] = n.Value
	}
	return r, nil
}

// complete checks a whole row and converts it to stored form.
func (m *meta) complete(r Row) error {
	for i := range r {
		f := &m.Fields[i]
		v, err := coerce(f, r[i])
		if err != nil {
			return err
		}
		if v.V == nil && (f.PrimaryKey || f.NotNull) {
			return fmt.Errorf("field %s needs a value", aql.Name(f.Name))
		}
		r[i] = v
	}
	return nil
}

func (m *meta) ref(r Row) aql.RecordRef {
	return aql.RecordRef{Collection: m.Name, Key: r[m.pk]}
}

func addEntry(c *engine.Collection, x *Index, columns []int, r Row, k []byte) error {
	if err := c.PutLater(append(entry(columns, r), k...), k); err != nil {
		return fmt.Errorf("index %s: %w", aql.Name(x.Name), err)
	}
	return nil
}

// store replaces one version of a record, which may be nil, with another.
func (t *table) store(old, new Row) error {
	is := new
	if is == nil {
		is = old
	}
	k := key(is[t.pk])
	switch {
	case new == nil:
		if err := t.c.Delete(k); err != nil {
			return err
		}
	default:
		var err error
		b := t.encode(new)
		if old == nil {
			err = t.c.Insert(k, b)
		} else {
			err = t.c.Update(k, b)
		}
		if errors.Is(err, engine.ErrExists) {
			return fmt.Errorf("a record with %s = %s already exists", aql.Name(t.primary().Name), new[t.pk])
		}
		if err != nil {
			return err
		}
	}
	for i := range t.Indexes {
		x, columns := &t.Indexes[i], t.columns[i]
		if old != nil && new != nil && bytes.Equal(entry(columns, old), entry(columns, new)) {
			continue
		}
		c, err := t.entriesOf(i)
		if err != nil {
			return err
		}
		if old != nil {
			if err := c.Delete(append(entry(columns, old), k...)); err != nil {
				return fmt.Errorf("%w: index %s of %s: %v", engine.ErrCorrupt, x.Name, t.Name, err)
			}
		}
		if new != nil {
			if err := addEntry(c, x, columns, new, k); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkUnique looks for another record with the same values. As in SQL, missing
// values do not count as the same.
func (t *table) checkUnique(c *engine.Collection, x *Index, columns []int, r Row) error {
	for _, f := range columns {
		if r[f].V == nil {
			return nil
		}
	}
	me := key(r[t.pk])
	s := startingWith(entry(columns, r))
	return c.Each(s.start, s.end, func(_, k []byte) error {
		if bytes.Equal(k, me) {
			return nil
		}
		b, err := t.c.Look(k)
		if err != nil {
			return err
		}
		o, err := t.decode(b)
		if err != nil {
			return err
		}
		var vals []string
		for i, f := range columns {
			if !aql.Equal(o[f], r[f]) {
				return nil // long texts can share an entry
			}
			vals = append(vals, aql.Name(x.Fields[i])+" = "+r[f].String())
		}
		return fmt.Errorf("%s and %s have the same %s, which must be unique", t.ref(o), t.ref(r), strings.Join(vals, ", "))
	})
}

// validate checks references and unique indexes for records just written. It runs
// after the whole statement, so that records may refer to each other.
func (t *table) validate(rows []Row) error {
	for i := range t.Fields {
		f := &t.Fields[i]
		if f.References == "" {
			continue
		}
		o, err := t.follow(f)
		if err != nil {
			return err
		}
		var known map[any]bool
		for _, r := range rows {
			v := r[i]
			if v.V == nil || known[v.V] {
				continue
			}
			if _, err := o.c.Look(key(v)); errors.Is(err, engine.ErrNotFound) {
				return fmt.Errorf("%s has %s = %s, but %s does not exist", t.ref(r), aql.Name(f.Name), v, aql.RecordRef{Collection: o.Name, Key: v})
			} else if err != nil {
				return err
			}
			if len(rows) > 1 {
				if known == nil {
					known = map[any]bool{}
				}
				known[v.V] = true
			}
		}
	}
	for i := range t.Indexes {
		x := &t.Indexes[i]
		if !x.Unique {
			continue
		}
		c, err := t.entriesOf(i)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err := t.checkUnique(c, x, t.columns[i], r); err != nil {
				return err
			}
		}
	}
	return nil
}

func Insert(tx *engine.Tx, q aql.Insert) (int, error) {
	t, err := open(tx, q.Collection)
	if err != nil {
		return 0, err
	}
	rows := make([]Row, 0, len(q.Rows))
	for _, in := range q.Rows {
		r, err := t.arrange(in)
		if err == nil {
			err = t.complete(r)
		}
		if err != nil {
			return 0, err
		}
		if err := t.store(nil, r); err != nil {
			return 0, err
		}
		rows = append(rows, r)
	}
	return len(rows), t.validate(rows)
}

// prepare checks a condition against the schema, so that a misspelt field or a
// value of the wrong type is an error rather than an empty result.
func (s *table) prepare(e aql.Expr) error { return prepare(e, s.resolve) }

func prepare(e aql.Expr, resolve func(path string) (*aql.Field, error)) error {
	if e == nil {
		return nil
	}
	return e.Walk(func(c *aql.Comparison) error {
		f, err := resolve(c.Field)
		if err != nil || c.Op == "IS NULL" {
			return err
		}
		if c.Op == "CONTAINS" || c.Op == "STARTS WITH" || c.Op == "ENDS WITH" {
			if f.Type != "TEXT" {
				return fmt.Errorf("%s needs a TEXT field, and %s is %s", c.Op, aql.Name(f.Name), f.Type)
			}
			return nil
		}
		if _, ok := c.Value.V.(float64); ok && f.Type == "INT" {
			return nil // comparing an integer field with 1.5 is meaningful
		}
		c.Value, err = coerce(f, c.Value)
		return err
	})
}

// lookup reads fields through references, remembering the records it has read.
type lookup struct {
	t    *table
	next map[int]*lookup // by the field followed
	rows map[any]Row
}

func newLookup(t *table) *lookup { return &lookup{t: t} }

// path is a field, or one reached through references.
type path struct {
	at   int
	next *path   // in the record referred to
	via  *lookup // which finds that record
}

func (l *lookup) path(name string) (*path, error) {
	head, rest, more := strings.Cut(name, aql.PathSep)
	i, ok := l.t.at[head]
	if !ok {
		_, err := l.t.field(head)
		return nil, err
	}
	p := &path{at: i}
	if !more {
		return p, nil
	}
	if p.via = l.next[i]; p.via == nil {
		o, err := l.t.follow(&l.t.Fields[i])
		if err != nil {
			return nil, err
		}
		if p.via = newLookup(o); l.next == nil {
			l.next = map[int]*lookup{}
		}
		l.next[i] = p.via
	}
	var err error
	p.next, err = p.via.path(rest)
	return p, err
}

func (p *path) get(r Row) (aql.Value, error) {
	if p.next == nil {
		return r[p.at], nil
	}
	return p.follow(r[p.at])
}

// follow continues from the reference v.
func (p *path) follow(v aql.Value) (aql.Value, error) {
	if v.V == nil {
		return v, nil
	}
	l := p.via
	o, ok := l.rows[v.V]
	if !ok {
		b, err := l.t.c.Look(key(v))
		if err != nil {
			return v, fmt.Errorf("%w: %s: %v", engine.ErrCorrupt, aql.RecordRef{Collection: l.t.Name, Key: v}, err)
		}
		if o, err = l.t.decode(b); err != nil {
			return v, err
		}
		if l.rows == nil {
			l.rows = map[any]Row{}
		}
		if len(l.rows) >= 10_000 {
			clear(l.rows)
		}
		l.rows[v.V] = o
	}
	return p.next.get(o)
}

type find struct {
	q                aql.Find
	t                *table
	fields           []string
	plan             *plan
	groups           *groups // if the results are totals
	sorted, returned int
	sort             time.Duration
}

func newFind(tx *engine.Tx, q aql.Find) (*find, error) {
	t, err := open(tx, q.Collection)
	if err != nil {
		return nil, err
	}
	f := &find{q: q, t: t, fields: q.Fields}
	if len(q.Fields) == 0 {
		for _, x := range t.Fields {
			f.fields = append(f.fields, x.Name)
		}
	}
	if grouped(q) {
		if f.groups, err = newGroups(t, q); err != nil {
			return nil, err
		}
	}
	check := f.fields
	if f.groups != nil {
		check = nil // done
	}
	if q.OrderBy != "" && f.groups == nil {
		check = append(check[:len(check):len(check)], q.OrderBy)
	}
	for _, x := range check {
		if _, err := t.resolve(x); err != nil {
			return nil, err
		}
	}
	if err := t.prepare(q.Where); err != nil {
		return nil, err
	}
	want := 0
	if q.Limit > 0 && q.OrderBy == "" && f.groups == nil {
		want = q.Offset + q.Limit
	}
	f.plan, err = t.plan(q.Where, want)
	return f, err
}

func (f *find) run() ([][]any, error) {
	if f.groups != nil {
		return f.runGroups()
	}
	type item struct {
		r  Row
		by aql.Value
	}
	var items []item
	look := f.plan.look
	var by *path
	if f.q.OrderBy != "" {
		var err error
		if by, err = look.path(f.q.OrderBy); err != nil {
			return nil, err
		}
	}
	paths := make([]*path, len(f.fields))
	for i, name := range f.fields {
		var err error
		if paths[i], err = look.path(name); err != nil {
			return nil, err
		}
	}
	want := make([]bool, len(f.t.Fields))
	for _, p := range paths {
		want[p.at] = true
	}
	if by != nil {
		want[by.at] = true
	}
	if n := len(f.plan.found); n > 0 {
		items = make([]item, 0, n)
	}
	width := len(f.t.Fields)
	space := make(Row, max(1, len(f.plan.found))*width)
	made := width
	err := f.plan.run(func(b []byte) error {
		if len(space) < width {
			made = min(2*made, 64*width)
			space = make(Row, made)
		}
		r, err := f.t.pick(space[:width:width], b, want)
		space = space[width:]
		if err != nil {
			return err
		}
		it := item{r: r}
		if by != nil {
			if it.by, err = by.get(r); err != nil {
				return err
			}
		}
		items = append(items, it)
		if f.q.OrderBy == "" && f.q.Limit > 0 && len(items) == f.q.Limit+f.q.Offset {
			return engine.ErrStop
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if f.q.OrderBy != "" {
		start := time.Now()
		sort.SliceStable(items, func(i, j int) bool {
			a, b := items[i].by, items[j].by
			if f.q.Desc {
				a, b = b, a
			}
			return less(a, b)
		})
		f.sorted, f.sort = len(items), time.Since(start)
	}
	items = items[min(f.q.Offset, len(items)):]
	if f.q.Limit > 0 && len(items) > f.q.Limit {
		items = items[:f.q.Limit]
	}
	f.returned = len(items)
	if len(items) == 0 {
		return nil, nil
	}
	out := make([][]any, len(items))
	cells := make([]any, len(items)*len(paths))
	for j, it := range items {
		row := cells[:len(paths):len(paths)]
		cells = cells[len(paths):]
		for i, p := range paths {
			v, err := p.get(it.r)
			if err != nil {
				return nil, err
			}
			row[i] = v.V
		}
		out[j] = row
	}
	return out, nil
}

// less orders values, with missing ones lowest.
func less(a, b aql.Value) bool {
	if a.V == nil || b.V == nil {
		return a.V == nil && b.V != nil
	}
	n, _ := aql.Compare(a, b)
	return n < 0
}

// Find returns the names of the results and the matching rows.
func Find(tx *engine.Tx, q aql.Find) ([]string, [][]any, error) {
	f, err := newFind(tx, q)
	if err != nil {
		return nil, nil, err
	}
	rows, err := f.run()
	names := make([]string, 0, len(f.fields))
	for i, p := range f.fields {
		switch _, _, total := aql.SplitAggregate(p); {
		case q.As != nil && q.As[i] != "":
			names = append(names, q.As[i])
		case total:
			names = append(names, aql.PathName(p))
		default:
			names = append(names, strings.ReplaceAll(p, aql.PathSep, "."))
		}
	}
	return names, rows, err
}

// matching collects before anything is changed, so that changes cannot affect
// which records are found.
func (t *table) matching(where aql.Expr) ([]Row, error) {
	if err := t.prepare(where); err != nil {
		return nil, err
	}
	p, err := t.plan(where, 0)
	if err != nil {
		return nil, err
	}
	var rows []Row
	err = p.run(func(b []byte) error {
		r, err := t.decode(b)
		rows = append(rows, r)
		return err
	})
	return rows, err
}

// Update returns the records it wrote.
func Update(tx *engine.Tx, q aql.Update) ([]aql.RecordRef, error) {
	t, err := open(tx, q.Collection)
	if err != nil {
		return nil, err
	}
	for name := range q.Set {
		f, err := t.field(name)
		if err != nil {
			return nil, err
		}
		if f.PrimaryKey {
			return nil, fmt.Errorf("the primary key %s cannot be changed; insert a new record", aql.Name(name))
		}
	}
	olds, err := t.matching(q.Where)
	if err != nil {
		return nil, err
	}
	var rows []Row
	var refs []aql.RecordRef
	for _, old := range olds {
		r := slices.Clone(old)
		for name, v := range q.Set {
			r[t.at[name]] = v
		}
		if err := t.complete(r); err != nil {
			return nil, err
		}
		if err := t.store(old, r); err != nil {
			return nil, err
		}
		rows = append(rows, r)
		refs = append(refs, t.ref(r))
	}
	return refs, t.validate(rows)
}

type referrer struct {
	t *table
	f *aql.Field
}

// referrers lists the fields that refer to a collection.
func referrers(tx *engine.Tx, name string) ([]referrer, error) {
	all, err := List(tx)
	if err != nil {
		return nil, err
	}
	var out []referrer
	for _, s := range all {
		if !slices.ContainsFunc(s.Fields, func(f aql.Field) bool { return f.References == name }) {
			continue
		}
		t, err := open(tx, s.Name)
		if err != nil {
			return nil, err
		}
		for i := range t.Fields {
			if t.Fields[i].References == name {
				out = append(out, referrer{t, &t.Fields[i]})
			}
		}
	}
	return out, nil
}

// referring returns the records whose field holds a key.
func (r referrer) referring(k aql.Value) ([]Row, error) {
	return r.t.matching(&aql.Comparison{Field: r.f.Name, Op: "=", Value: k})
}

// Removed says what a REMOVE did, including through references.
type Removed struct {
	Matched, Cascaded, Cleared int
	Changed                    []aql.RecordRef
}

func Remove(tx *engine.Tx, q aql.Remove) (*Removed, error) {
	t, err := open(tx, q.Collection)
	if err != nil {
		return nil, err
	}
	rows, err := t.matching(q.Where)
	if err != nil {
		return nil, err
	}
	res := &Removed{Matched: len(rows)}
	type batch struct {
		t    *table
		rows []Row
	}
	type refusal struct {
		by   referrer
		refs []Row
		t    *table
	}
	var refusals []refusal
	// Removing a batch before looking for what refers to it ends cycles.
	for todo := []batch{{t, rows}}; len(todo) > 0; todo = todo[1:] {
		b := todo[0]
		var gone []Row
		for _, r := range b.rows {
			if _, err := b.t.c.Look(key(b.t.ref(r).Key)); errors.Is(err, engine.ErrNotFound) {
				continue // reached by two routes
			} else if err != nil {
				return nil, err
			}
			if err := b.t.store(r, nil); err != nil {
				return nil, err
			}
			gone = append(gone, r)
			res.Changed = append(res.Changed, b.t.ref(r))
		}
		if len(gone) == 0 {
			continue
		}
		refs, err := referrers(tx, b.t.Name)
		if err != nil {
			return nil, err
		}
		for _, by := range refs {
			if by.f.OnRemove == "" {
				refusals = append(refusals, refusal{by, gone, b.t})
				continue
			}
			for _, r := range gone {
				rs, err := by.referring(b.t.ref(r).Key)
				if err != nil {
					return nil, err
				}
				if by.f.OnRemove == "CASCADE" {
					if len(rs) > 0 {
						todo = append(todo, batch{by.t, rs})
					}
					continue
				}
				for _, old := range rs {
					new := slices.Clone(old)
					new[by.t.at[by.f.Name]] = aql.Value{}
					if err := by.t.store(old, new); err != nil {
						return nil, err
					}
					res.Cleared++
					res.Changed = append(res.Changed, by.t.ref(old))
				}
			}
		}
	}
	// Only now is it known which records are left.
	for _, x := range refusals {
		for _, r := range x.refs {
			rs, err := x.by.referring(x.t.ref(r).Key)
			if err != nil {
				return nil, err
			}
			if len(rs) > 0 {
				return nil, fmt.Errorf("%s cannot be removed: %s refers to it through %s", x.t.ref(r), x.by.t.ref(rs[0]), aql.Name(x.by.f.Name))
			}
		}
	}
	res.Cascaded = len(res.Changed) - res.Cleared - res.Matched
	return res, nil
}

// Get returns a record as text and a revision that changes with its content. The
// reference is returned in stored form. ok is false if there is no such record.
func Get(tx *engine.Tx, ref aql.RecordRef) (full aql.RecordRef, content, rev string, ok bool, err error) {
	t, err := open(tx, ref.Collection)
	if err != nil {
		return ref, "", "", false, err
	}
	if ref.Key, err = coerce(t.primary(), ref.Key); err != nil {
		return ref, "", "", false, err
	}
	if ref.Key.V == nil {
		return ref, "", "", false, errors.New("a primary key cannot be NULL")
	}
	b, err := t.c.Look(key(ref.Key))
	if errors.Is(err, engine.ErrNotFound) {
		return ref, "", "", false, nil
	}
	if err != nil {
		return ref, "", "", false, err
	}
	r, err := t.decode(b)
	if err != nil {
		return ref, "", "", false, err
	}
	var parts []string
	for i, v := range r {
		if v.V != nil {
			parts = append(parts, aql.Name(t.Fields[i].Name)+": "+v.String())
		}
	}
	if b, err = t.asJSON(r); err != nil {
		return ref, "", "", false, err
	}
	sum := sha256.Sum256(b)
	return ref, "{" + strings.Join(parts, ", ") + "}", hex.EncodeToString(sum[:16]), true, nil
}

// Exists reports whether a collection exists.
func Exists(tx *engine.Tx, name string) (bool, error) {
	_, ok, err := kv.Get[Schema](tx, kv.Schemas, name)
	return ok, err
}
