package record

import (
	"bytes"
	"slices"
	"strings"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
)

// Earlier lists the collections whose keys have an earlier form, which takes more space.
// It lists none while a branch keeps records of its own, since those have the same keys.
func Earlier(tx *engine.Tx) (names []string, err error) {
	names, err = tx.Collections()
	if err != nil || slices.ContainsFunc(names, func(n string) bool {
		return strings.HasPrefix(n, ownPrefix) || strings.HasPrefix(n, basePrefix)
	}) {
		return nil, err
	}
	names = nil
	err = kv.Scan(tx, kv.Schemas, "", func(name string, s Schema) error {
		if s.Format < keyFormat {
			names = append(names, name)
		}
		return nil
	})
	return names, err
}

// Shorten writes one of those collections and its indexes again with keys of the present
// form.
func Shorten(tx *engine.Tx, name string) error {
	t, err := open(tx, Main, name)
	if err != nil {
		return err
	}
	s := t.Schema
	s.Format = keyFormat
	m := newMeta(s)
	type pair struct{ k, v []byte }
	records := []pair{}
	entries := make([][]pair, len(t.Indexes))
	columns := make([][]int, len(t.Indexes))
	for i := range s.Indexes {
		columns[i] = m.positions(&s.Indexes[i])
	}
	err = t.c.Each(nil, nil, func(_, b []byte) error {
		r, err := t.decode(b)
		if err != nil {
			return err
		}
		k := m.key(r[m.pk])
		records = append(records, pair{k, m.encode(r)})
		for i := range entries {
			entries[i] = append(entries[i], pair{k: append(m.entry(columns[i], r), k...)})
		}
		return nil
	})
	if err != nil {
		return err
	}
	replace := func(name string, with []pair) error {
		if err := tx.DropCollection(name); err != nil {
			return err
		}
		c, err := tx.CreateCollection(name)
		if err != nil {
			return err
		}
		for _, p := range with {
			if err := c.Put(p.k, p.v); err != nil {
				return err
			}
		}
		return nil
	}
	if err := replace(prefix+name, records); err != nil {
		return err
	}
	for i := range entries {
		slices.SortFunc(entries[i], func(a, b pair) int { return bytes.Compare(a.k, b.k) })
		if err := replace(m.indexName(&s.Indexes[i]), entries[i]); err != nil {
			return err
		}
	}
	return saveSchema(tx, s)
}
