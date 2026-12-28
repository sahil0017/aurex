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
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

const prefix = "rec/"

type Schema struct {
	Name    string
	Fields  []aql.Field
	Indexes []Index `json:",omitempty"`
	Format  int     `json:",omitempty"` // see keyFormat
	// Key names the fields of the primary key in order, if there are several.
	Key      []string  `json:",omitempty"`
	Triggers []Trigger `json:",omitempty"`
	// Checks are conditions that no record may fail.
	Checks []string `json:",omitempty"`
}

// Index orders records by some fields. Its entries are the encoded fields and then the
// primary key. They hold nothing, or in databases from before data format 2, the primary
// key again.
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
	hint := ""
	if i := strings.IndexByte(name, '-'); i > 0 && slices.ContainsFunc(s.Fields, func(f aql.Field) bool { return f.Name == name[:i] }) {
		hint = "; to subtract, put spaces around the -"
	}
	return nil, fmt.Errorf("collection %s has no field %s%s", aql.Name(s.Name), aql.Name(name), hint)
}

// meta is a schema with what is worked out from it. It is shared, so it must never
// be modified.
type meta struct {
	Schema
	at      map[string]int // field positions
	pk      int            // the primary key, or -1 if that has several fields
	pks     []int          // all the fields of the primary key, in order
	kinds   []fieldKind
	first   int      // where a stored record's values start
	records string   // the collection holding the records
	entries []string // and those holding each index
	columns [][]int  // the positions of each index's fields
	rules   *rules   // from DEFAULT and CHECK, if there are any
	fires   []trigger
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
	m.pks = []int{m.pk}
	if s.Key != nil {
		m.pk, m.pks = -1, m.positions(&Index{Fields: s.Key})
	}
	m.rules = newRules(m)
	for i := range s.Indexes {
		x := &s.Indexes[i]
		m.entries = append(m.entries, s.indexName(x))
		m.columns = append(m.columns, m.positions(x))
	}
	m.fires = newTriggers(s.Triggers)
	return m
}

func (m *meta) positions(x *Index) (out []int) {
	for _, f := range x.Fields {
		out = append(out, m.at[f])
	}
	return out
}

// primary is the first field of the primary key, which is usually the only one.
func (m *meta) primary() *aql.Field { return &m.Fields[m.pks[0]] }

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
	branch  string
	c       *layer
	indexed []*layer // by index, once used
}

// open remembers tables in the transaction. saveSchema, Drop, Fork and Close forget them.
func open(tx *engine.Tx, branch, name string) (*table, error) {
	at := prefix + name
	if branch != Main {
		at = ownName(branch, at)
	}
	if t, ok := tx.Memo[at].(*table); ok {
		return t, nil
	}
	m, err := findMeta(tx, name)
	if err != nil {
		return nil, err
	}
	c, err := newLayer(tx, branch, m.records)
	if err != nil {
		return nil, err
	}
	t := &table{meta: m, tx: tx, branch: branch, c: c}
	if tx.Memo == nil {
		tx.Memo = map[string]any{}
	}
	tx.Memo[at] = t
	return t, nil
}

// findMeta reads a schema. They are shared until saveSchema or Drop changes one.
func findMeta(tx *engine.Tx, name string) (*meta, error) {
	shared := tx.Shared()
	if shared != nil {
		if m, ok := shared.Load(name); ok {
			return m.(*meta), nil
		}
	}
	m, err := metas.Get(tx, kv.Schemas, name, parseMeta)
	if err == nil && m == nil {
		err = &ErrUnknown{strings.Clone(name)}
	}
	if err == nil && shared != nil {
		shared.Store(strings.Clone(name), m)
	}
	return m, err
}

func saveSchema(tx *engine.Tx, s Schema) error {
	clear(tx.Memo)
	tx.ForgetShared()
	return kv.Put(tx, kv.Schemas, s.Name, s)
}

// entriesOf returns the collection holding the entries of index i.
func (t *table) entriesOf(i int) (*layer, error) {
	if t.indexed == nil {
		t.indexed = make([]*layer, len(t.entries))
	}
	if t.indexed[i] == nil {
		c, err := newLayer(t.tx, t.branch, t.entries[i])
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
	return open(t.tx, t.branch, f.References)
}

// mayFollow asks whether the query may read the collection a field refers to.
func (t *table) mayFollow(f *aql.Field) error {
	if t.tx.Allow == nil || f.References == "" || f.References == t.Name {
		return nil
	}
	return t.tx.Allow(f.References)
}

// resolve finds the field at the end of a path such as customer.region.name.
func (t *table) resolve(path string) (*aql.Field, error) {
	if aql.IsCalc(path) {
		return typed(path, t.resolve)
	}
	head, rest, more := strings.Cut(path, aql.PathSep)
	f, err := t.field(head)
	if err != nil || !more {
		return f, err
	}
	if f.References == "" {
		return nil, fmt.Errorf("%s in %s does not refer to another collection, so %s cannot be followed", aql.Name(head), aql.Name(t.Name), aql.PathName(path))
	}
	if err := t.mayFollow(f); err != nil {
		return nil, err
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
	} else if ok && q.IfMissing {
		return nil
	} else if ok {
		return fmt.Errorf("collection %s already exists", aql.Name(q.Name))
	}
	if ok, err := IsView(tx, q.Name); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("%s is a view", aql.Name(q.Name))
	}
	s := Schema{Name: q.Name, Fields: q.Fields, Format: keyFormat, Checks: q.Checks, Key: q.Key}
	keys, seen := 0, map[string]bool{}
	for _, f := range q.Fields {
		if seen[f.Name] {
			return fmt.Errorf("field %s is defined twice", aql.Name(f.Name))
		}
		seen[f.Name] = true
		if f.PrimaryKey {
			keys++
			if f.Type == "FLOAT" || f.Type == "BOOL" || f.Type == "DECIMAL" {
				return fmt.Errorf("a %s field cannot be the primary key", f.Type)
			}
		}
	}
	if keys != max(1, len(q.Key)) {
		return errors.New("a collection needs one primary key; for one of several fields, write PRIMARY KEY (a, b) after them")
	}
	for _, f := range q.Fields {
		if f.References == "" {
			continue
		}
		target := newMeta(s)
		if f.References != q.Name {
			t, err := open(tx, Main, f.References)
			if err != nil {
				return fmt.Errorf("field %s: %w", aql.Name(f.Name), err)
			}
			target = t.meta
		}
		if err := checkReference(&f, target); err != nil {
			return err
		}
		if to := q.Targets[f.Name]; to != "" && to != target.primary().Name {
			return fmt.Errorf("field %s: a reference is to the primary key of %s, which is %s, not %s", aql.Name(f.Name), aql.Name(f.References), aql.Name(target.primary().Name), aql.Name(to))
		}
		s.Indexes = append(s.Indexes, Index{Name: refIndex(f.Name), Fields: []string{f.Name}, Reference: true})
	}
	if err := newMeta(s).rules.valid(); err != nil {
		return err
	}
	if _, err := tx.CreateCollection(prefix + q.Name); err != nil {
		return err
	}
	for i := range s.Indexes {
		if _, err := tx.CreateCollection(s.indexName(&s.Indexes[i])); err != nil {
			return err
		}
	}
	if err := saveSchema(tx, s); err != nil {
		return err
	}
	for _, fields := range q.Unique {
		x := aql.CreateIndex{Name: "unique_" + plain(strings.Join(fields, "_")), Collection: q.Name, Fields: fields, Unique: true}
		if err := CreateIndex(tx, x); err != nil {
			return err
		}
	}
	return nil
}

func Drop(tx *engine.Tx, name string) error {
	if err := settled(tx, name); err != nil {
		return err
	}
	t, err := open(tx, Main, name)
	if err != nil {
		return err
	}
	refs, err := referrers(t)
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
	if err := tx.DropCollection(prefix + name); err != nil {
		return err
	}
	return checkTriggers(tx)
}

func CreateIndex(tx *engine.Tx, q aql.CreateIndex) error {
	if err := settled(tx, q.Collection); err != nil {
		return err
	}
	t, err := open(tx, Main, q.Collection)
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
	made, err := tx.CreateCollection(t.indexName(&x))
	if err != nil {
		return err
	}
	c := &layer{tx: tx, name: t.indexName(&x), branch: Main, c: made, raw: true}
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
		return t.addEntry(c, &x, columns, r, k)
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
	if err := settled(tx, q.Collection); err != nil {
		return err
	}
	t, err := open(tx, Main, q.Collection)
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
	if f.Type == "DECIMAL" && v.V != nil {
		return coerceDecimal(f, v)
	}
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

func coerceDecimal(f *aql.Field, v aql.Value) (aql.Value, error) {
	d, err := aql.ToDecimal(v)
	if err != nil {
		return v, fmt.Errorf("field %s is %s: %w", aql.Name(f.Name), f.TypeName(), err)
	}
	out, ok := d.To(f.Places)
	if !ok || out.Units >= pow10(f.Digits) || out.Units <= -pow10(f.Digits) {
		return v, fmt.Errorf("field %s is %s and cannot hold %s exactly", aql.Name(f.Name), f.TypeName(), v)
	}
	return aql.Value{V: out}, nil
}

func pow10(n uint8) int64 {
	out := int64(1)
	for range n {
		out *= 10
	}
	return out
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
	if m.rules != nil {
		return m.rules.check(m, r)
	}
	return nil
}

func (m *meta) ref(r Row) aql.RecordRef {
	if m.pk < 0 {
		vs := make([]aql.Value, len(m.pks))
		for i, at := range m.pks {
			vs[i] = r[at]
		}
		return aql.RecordRef{Collection: m.Name, Key: aql.KeyOf(vs...)}
	}
	return aql.RecordRef{Collection: m.Name, Key: r[m.pk]}
}

func (m *meta) addEntry(c *layer, x *Index, columns []int, r Row, k []byte) error {
	if err := c.PutLater(append(m.entry(columns, r), k...), nil); err != nil {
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
	k := t.keyOf(is)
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
			var is []string
			for _, at := range t.pks {
				is = append(is, aql.Name(t.Fields[at].Name)+" = "+new[at].String())
			}
			return fmt.Errorf("a record with %s already exists", strings.Join(is, " and "))
		}
		if err != nil {
			return err
		}
	}
	for i := range t.Indexes {
		x, columns := &t.Indexes[i], t.columns[i]
		if old != nil && new != nil && bytes.Equal(t.entry(columns, old), t.entry(columns, new)) {
			continue
		}
		c, err := t.entriesOf(i)
		if err != nil {
			return err
		}
		if old != nil {
			if err := c.Delete(append(t.entry(columns, old), k...)); err != nil {
				return fmt.Errorf("%w: index %s of %s: %v", engine.ErrCorrupt, x.Name, t.Name, err)
			}
		}
		if new != nil {
			if err := t.addEntry(c, x, columns, new, k); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkUnique looks for another record with the same values. As in SQL, missing
// values do not count as the same.
func (t *table) checkUnique(c *layer, x *Index, columns []int, r Row) error {
	for _, f := range columns {
		if r[f].V == nil {
			return nil
		}
	}
	me := t.keyOf(r)
	s := startingWith(t.entry(columns, r))
	return c.Each(s.start, s.end, func(e, _ []byte) error {
		k := t.primaryIn(columns, e)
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
			if _, err := o.c.Look(o.key(v)); errors.Is(err, engine.ErrNotFound) {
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

func Insert(tx *engine.Tx, branch string, q aql.Insert) (int, error) {
	t, err := open(tx, branch, q.Collection)
	if err != nil {
		return 0, err
	}
	rows := make([]Row, 0, len(q.Rows))
	for _, in := range q.Rows {
		r, err := t.arrange(in)
		if err == nil && t.rules != nil {
			err = t.rules.fill(t, in, r)
		}
		if err == nil && t.fires != nil {
			err = t.fireBefore("INSERT", nil, r)
		}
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
	if err := t.validate(rows); err != nil {
		return 0, err
	}
	if t.fires != nil {
		for _, r := range rows {
			if err := t.fire(false, "INSERT", nil, r); err != nil {
				return 0, err
			}
		}
	}
	return len(rows), nil
}

// prepare checks a condition against the schema, so that a misspelt field or a
// value of the wrong type is an error rather than an empty result.
func (s *table) prepare(e aql.Expr) error {
	if e == nil {
		return nil
	}
	err := e.Walk(func(c *aql.Comparison) (err error) {
		if c.Field, err = s.localAll(c.Field); err == nil && c.Other != "" {
			c.Other, err = s.localAll(c.Other)
		}
		return err
	})
	if err != nil {
		return err
	}
	return prepare(e, s.resolve)
}

func prepare(e aql.Expr, resolve func(path string) (*aql.Field, error)) error {
	if e == nil {
		return nil
	}
	return e.Walk(func(c *aql.Comparison) error {
		f, err := resolve(c.Field)
		if err != nil || c.Op == "IS NULL" {
			return err
		}
		if c.Other != "" {
			o, err := resolve(c.Other)
			if err != nil {
				if !strings.Contains(c.Other, aql.PathSep) {
					err = fmt.Errorf("%w; if it is text, put it in quotes", err)
				}
				return err
			}
			return comparable(c, f, o)
		}
		if c.Op == "CONTAINS" || c.Op == "STARTS WITH" || c.Op == "ENDS WITH" || c.Op == "LIKE" {
			if f.Type != "TEXT" {
				return fmt.Errorf("%s needs a TEXT field, and %s is %s", c.Op, aql.Name(f.Name), f.Type)
			}
			return nil
		}
		if c.List != nil {
			return suitList(f, c.List)
		}
		c.Value, err = suit(f, c.Value, c.Found)
		return err
	})
}

// comparable checks that two fields can be compared exactly.
func comparable(c *aql.Comparison, a, b *aql.Field) error {
	exact := func(f *aql.Field) bool { return f.Type == "INT" || f.Type == "DECIMAL" }
	numbers := func(a, b *aql.Field) bool { return a.Type == "INT" && b.Type == "FLOAT" }
	if a.Type == b.Type || exact(a) && exact(b) || numbers(a, b) || numbers(b, a) {
		return nil
	}
	return fmt.Errorf("cannot compare %s, which is %s, with %s, which is %s", aql.PathName(c.Field), a.TypeName(), aql.PathName(c.Other), b.TypeName())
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
		if err := l.t.mayFollow(&l.t.Fields[i]); err != nil {
			return nil, err
		}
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
		b, err := l.t.c.Look(l.t.key(v))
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

// less orders values, with missing ones lowest.
func less(a, b aql.Value) bool { return order(a, b) < 0 }

func order(a, b aql.Value) int {
	switch {
	case a.V == nil && b.V == nil:
		return 0
	case a.V == nil:
		return -1
	case b.V == nil:
		return 1
	}
	n, _ := aql.Compare(a, b)
	return n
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
func Update(tx *engine.Tx, branch string, q aql.Update) ([]aql.RecordRef, error) {
	t, err := open(tx, branch, q.Collection)
	if err != nil {
		return nil, err
	}
	names := slices.Collect(maps.Keys(q.Set))
	from := map[string]reader[Row]{}
	look := newLookup(t)
	for name, src := range q.From {
		names = append(names, name)
		if src, err = t.localAll(src); err != nil {
			return nil, err
		}
		if _, err := t.resolve(src); err != nil {
			return nil, fmt.Errorf("%w; if it is text, put it in quotes", err)
		}
		if from[name], err = calculate(src, t.resolve, func(leaf string) (reader[Row], error) {
			p, err := look.path(leaf)
			if err != nil {
				return nil, err
			}
			return p.get, nil
		}); err != nil {
			return nil, err
		}
	}
	for _, name := range names {
		f, err := t.field(name)
		if err != nil {
			return nil, err
		}
		if f.PrimaryKey {
			return nil, fmt.Errorf("the primary key %s cannot be changed; insert a new record", aql.Name(name))
		}
	}
	where, err := (&solver{tx: tx, branch: branch}).solve(q.Where)
	if err != nil {
		return nil, err
	}
	olds, err := t.matching(where)
	if err != nil {
		return nil, err
	}
	return t.change(olds, func(_ int, old, r Row) error {
		for name, v := range q.Set {
			r[t.at[name]] = v
		}
		for name, read := range from { // all from what the record was
			i := t.at[name]
			v, err := read(old)
			if err == nil {
				r[i], err = fit(&t.Fields[i], v)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// change gives records new values, which set puts in place of the old ones. It returns
// the records written.
func (t *table) change(olds []Row, set func(i int, old, r Row) error) ([]aql.RecordRef, error) {
	var rows []Row
	var refs []aql.RecordRef
	for i, old := range olds {
		r := slices.Clone(old)
		if err := set(i, old, r); err != nil {
			return nil, err
		}
		if t.fires != nil {
			if err := t.fireBefore("UPDATE", old, r); err != nil {
				return nil, err
			}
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
	if err := t.validate(rows); err != nil {
		return nil, err
	}
	if t.fires != nil {
		for i, r := range rows {
			if err := t.fire(false, "UPDATE", olds[i], r); err != nil {
				return nil, err
			}
		}
	}
	return refs, nil
}

type referrer struct {
	t *table
	f *aql.Field
}

// referrers lists the fields that refer to a collection.
func referrers(to *table) ([]referrer, error) {
	name := to.Name
	all, err := List(to.tx)
	if err != nil {
		return nil, err
	}
	var out []referrer
	for _, s := range all {
		if !slices.ContainsFunc(s.Fields, func(f aql.Field) bool { return f.References == name }) {
			continue
		}
		t, err := open(to.tx, to.branch, s.Name)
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

func Remove(tx *engine.Tx, branch string, q aql.Remove) (*Removed, error) {
	t, err := open(tx, branch, q.Collection)
	if err != nil {
		return nil, err
	}
	where, err := (&solver{tx: tx, branch: branch}).solve(q.Where)
	if err != nil {
		return nil, err
	}
	rows, err := t.matching(where)
	if err != nil {
		return nil, err
	}
	return t.remove(rows)
}

func (t *table) remove(rows []Row) (*Removed, error) {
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
	type event struct {
		t        *table
		what     string
		old, new Row
	}
	var events []event // for triggers that run after it all
	// Removing a batch before looking for what refers to it ends cycles.
	for todo := []batch{{t, rows}}; len(todo) > 0; todo = todo[1:] {
		b := todo[0]
		var gone []Row
		for _, r := range b.rows {
			if _, err := b.t.c.Look(b.t.keyOf(r)); errors.Is(err, engine.ErrNotFound) {
				continue // reached by two routes
			} else if err != nil {
				return nil, err
			}
			if b.t.fires != nil {
				if err := b.t.fire(true, "DELETE", r, nil); err != nil {
					return nil, err
				}
				events = append(events, event{b.t, "DELETE", r, nil})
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
		refs, err := referrers(b.t)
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
					if by.t.fires != nil {
						if err := by.t.fireBefore("UPDATE", old, new); err != nil {
							return nil, err
						}
						if new[by.t.at[by.f.Name]].V != nil {
							return nil, fmt.Errorf("a trigger gave %s a value for %s, which was being cleared", by.t.ref(old), aql.Name(by.f.Name))
						}
						if err := by.t.complete(new); err != nil {
							return nil, err
						}
						events = append(events, event{by.t, "UPDATE", old, new})
					} else if by.t.rules != nil {
						if err := by.t.rules.check(by.t.meta, new); err != nil {
							return nil, err
						}
					}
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
	for _, e := range events {
		if err := e.t.fire(false, e.what, e.old, e.new); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// Get returns a record as text and a revision that changes with its content. The
// reference is returned in stored form. ok is false if there is no such record.
func Get(tx *engine.Tx, branch string, ref aql.RecordRef) (full aql.RecordRef, content, rev string, ok bool, err error) {
	t, err := open(tx, branch, ref.Collection)
	if err != nil {
		return ref, "", "", false, err
	}
	vs, err := aql.KeyValues(ref.Key)
	if err != nil {
		return ref, "", "", false, err
	}
	if len(vs) != len(t.pks) {
		return ref, "", "", false, fmt.Errorf("the primary key of %s has %d fields, and %s gives %d", aql.Name(t.Name), len(t.pks), ref, len(vs))
	}
	for i, at := range t.pks {
		if vs[i], err = coerce(&t.Fields[at], vs[i]); err != nil {
			return ref, "", "", false, err
		}
		if vs[i].V == nil {
			return ref, "", "", false, errors.New("a primary key cannot be NULL")
		}
	}
	ref.Key = aql.KeyOf(vs...)
	b, err := t.c.Look(t.keyFrom(vs))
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
