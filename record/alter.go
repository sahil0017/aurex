package record

import (
	"bytes"
	"errors"
	"fmt"
	"slices"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// Alter adds, renames or drops a field. It returns the records whose content changed,
// which includes the name of a field that has a value.
func Alter(tx *engine.Tx, q aql.AlterCollection) ([]aql.RecordRef, error) {
	if err := settled(tx, q.Collection); err != nil {
		return nil, err
	}
	t, err := open(tx, Main, q.Collection)
	if err != nil {
		return nil, err
	}
	s := t.Schema
	s.Fields, s.Indexes = slices.Clone(s.Fields), slices.Clone(s.Indexes)
	name := q.Field.Name
	at, exists := t.at[name]
	if q.What != "ADD" && !exists {
		_, err := t.field(name)
		return nil, err
	}
	unused := func(name string) error {
		if _, taken := t.at[name]; taken {
			return fmt.Errorf("%s already has a field %s", aql.Name(t.Name), aql.Name(name))
		}
		if t.index(refIndex(name)) != nil {
			return fmt.Errorf("%s already has an index named %s", aql.Name(t.Name), aql.Name(refIndex(name)))
		}
		return nil
	}
	var fill aql.Value
	var change func(Row) Row // from the old fields to the new
	oldIndex, newIndex := "", ""
	switch q.What {
	case "ADD":
		if err := unused(name); err != nil {
			return nil, err
		}
		if fill, err = t.addField(&s, q); err != nil {
			return nil, err
		}
		if q.Field.References != "" {
			newIndex = refIndex(name)
		}
		change = func(r Row) Row { return append(r, fill) }
	case "RENAME":
		if err := unused(q.To); err != nil {
			return nil, err
		}
		s.Fields[at].Name = q.To
		if i := slices.Index(s.Key, name); i >= 0 {
			s.Key = slices.Clone(s.Key)
			s.Key[i] = q.To
		}
		for i := range s.Indexes {
			x := &s.Indexes[i]
			x.Fields = slices.Clone(x.Fields)
			for j, f := range x.Fields {
				if f == name {
					x.Fields[j] = q.To
				}
			}
			if x.Reference && x.Name == refIndex(name) {
				oldIndex, newIndex = x.Name, refIndex(q.To)
				x.Name = newIndex
			}
		}
		change = func(r Row) Row { return r }
	case "DROP":
		if slices.Contains(t.pks, at) {
			return nil, errors.New("the primary key cannot be dropped")
		}
		for _, x := range t.Indexes {
			if !x.Reference && slices.Contains(x.Fields, name) {
				return nil, fmt.Errorf("index %s uses %s; DROP INDEX %[1]s ON %[3]s first", aql.Name(x.Name), aql.Name(name), aql.Name(t.Name))
			}
		}
		if t.Fields[at].References != "" {
			oldIndex = refIndex(name)
		}
		s.Fields = slices.Delete(s.Fields, at, at+1)
		s.Indexes = slices.DeleteFunc(s.Indexes, func(x Index) bool { return x.Name == oldIndex })
		change = func(r Row) Row { return slices.Delete(r, at, at+1) }
	}

	if q.What != "ADD" {
		if text, ok := t.rules.mentions(name); ok {
			return nil, fmt.Errorf("CHECK (%s) uses %s, so it cannot be changed", text, aql.Name(name))
		}
	}
	m := newMeta(s)
	if err := m.rules.valid(); err != nil {
		return nil, err
	}
	if oldIndex != "" {
		if err := tx.DropCollection(t.indexName(&Index{Name: oldIndex})); err != nil {
			return nil, err
		}
	}
	var made *layer
	var x *Index
	if newIndex != "" {
		x = m.index(newIndex)
		c, err := tx.CreateCollection(m.indexName(x))
		if err != nil {
			return nil, err
		}
		made = &layer{tx: tx, name: m.indexName(x), branch: Main, c: c, raw: true}
	}
	// Read everything before writing, since writing moves what is being read.
	type write struct{ k, b []byte }
	var writes []write
	var changed []aql.RecordRef
	n := 0
	err = t.c.Each(nil, nil, func(k, b []byte) error {
		n++
		old, err := t.decode(b)
		if err != nil {
			return err
		}
		ref := t.ref(old)
		if q.What == "ADD" && fill.V != nil || q.What != "ADD" && old[at].V != nil {
			changed = append(changed, ref)
		}
		r := change(old)
		if made != nil {
			if err := m.addEntry(made, x, m.positions(x), r, bytes.Clone(k)); err != nil {
				return err
			}
		}
		if now := m.encode(r); !bytes.Equal(now, b) {
			writes = append(writes, write{bytes.Clone(k), now})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if n > 0 && q.What == "ADD" && q.Field.NotNull && fill.V == nil {
		return nil, fmt.Errorf("field %s is NOT NULL, so existing records need a value: add FILL and one", aql.Name(name))
	}
	for _, w := range writes {
		if err := t.c.c.Update(w.k, w.b); err != nil {
			return nil, err
		}
	}
	if err := saveSchema(tx, s); err != nil {
		return nil, err
	}
	return changed, checkTriggers(tx)
}

// addField checks a new field, puts it in s with any index it needs, and returns what
// existing records get.
func (t *table) addField(s *Schema, q aql.AlterCollection) (aql.Value, error) {
	var fill aql.Value
	f := q.Field
	if f.PrimaryKey {
		return fill, errors.New("a collection has one primary key, which is chosen when it is created")
	}
	s.Fields = append(s.Fields, f)
	if q.Fill != nil {
		var err error
		if fill, err = coerce(&f, *q.Fill); err != nil {
			return fill, err
		}
	} else if f.Default != "" { // as in SQL, existing records get it too
		x, err := new(rules).read(f.Default, nil)
		var v any
		if err == nil {
			v, err = x.get(nil, nil, now(t.tx))
		}
		if err == nil {
			fill, err = coerceTo(&f, v)
		}
		if err != nil {
			return fill, fmt.Errorf("DEFAULT of %s: %w", aql.Name(f.Name), err)
		}
	}
	if f.References == "" {
		return fill, nil
	}
	o, err := t.follow(&f)
	if err != nil {
		return fill, fmt.Errorf("field %s: %w", aql.Name(f.Name), err)
	}
	if err := checkReference(&f, o.meta); err != nil {
		return fill, err
	}
	s.Indexes = append(s.Indexes, Index{Name: refIndex(f.Name), Fields: []string{f.Name}, Reference: true})
	if fill.V == nil {
		return fill, nil
	}
	if _, err := o.c.Look(o.key(fill)); errors.Is(err, engine.ErrNotFound) {
		return fill, fmt.Errorf("%s does not exist", aql.RecordRef{Collection: o.Name, Key: fill})
	} else if err != nil {
		return fill, err
	}
	return fill, nil
}

// checkReference checks a field that refers to a collection.
func checkReference(f *aql.Field, target *meta) error {
	if target.pk < 0 {
		return fmt.Errorf("field %s cannot refer to %s, whose primary key has several fields; a reference holds one", aql.Name(f.Name), aql.Name(target.Name))
	}
	if k := target.primary(); k.Type != f.Type {
		return fmt.Errorf("field %s is %s but the primary key of %s is %s", aql.Name(f.Name), f.Type, aql.Name(target.Name), k.Type)
	}
	if f.OnRemove == "SET NULL" && (f.NotNull || f.PrimaryKey) {
		return fmt.Errorf("field %s cannot be both required and SET NULL", aql.Name(f.Name))
	}
	return nil
}
