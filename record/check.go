package record

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// Check verifies that indexes list exactly the records there are, and that every
// reference leads somewhere.
func Check(tx *engine.Tx) error {
	open := []string{Main}
	f := forksOf(tx)
	for i := 0; i < len(open); i++ {
		if err := check(tx, open[i]); err != nil {
			return err
		}
		kids, err := f.of(tx, open[i])
		if err != nil {
			return err
		}
		open = append(open, kids...)
	}
	return nil
}

func check(tx *engine.Tx, branch string) error {
	all, err := List(tx)
	if err != nil {
		return err
	}
	for _, s := range all {
		t, err := open(tx, branch, s.Name)
		if err != nil {
			return err
		}
		n := 0
		var rows []Row
		check := func() error {
			err := t.validate(rows)
			rows = rows[:0]
			return err
		}
		err = t.c.Each(nil, nil, func(k, b []byte) error {
			n++
			r, err := t.decode(b)
			if err != nil {
				return err
			}
			if !bytes.Equal(k, t.key(t.ref(r).Key)) {
				return fmt.Errorf("%s is stored under another key", t.ref(r))
			}
			for i := range t.Indexes {
				c, err := t.entriesOf(i)
				if err != nil {
					return err
				}
				if v, err := c.Look(append(t.entry(t.columns[i], r), k...)); errors.Is(err, engine.ErrNotFound) || err == nil && len(v) > 0 && !bytes.Equal(v, k) {
					return fmt.Errorf("%s is missing from index %s", t.ref(r), aql.Name(t.Indexes[i].Name))
				} else if err != nil {
					return err
				}
			}
			if rows = append(rows, r); len(rows) == 1000 {
				return check()
			}
			return nil
		})
		if err == nil {
			err = check()
		}
		for i := 0; i < len(t.Indexes) && err == nil; i++ {
			var c *layer
			if c, err = t.entriesOf(i); err != nil {
				break
			}
			m := 0
			if err = c.Each(nil, nil, func(_, _ []byte) error { m++; return nil }); err == nil && m != n {
				err = fmt.Errorf("index %s of %s has %d entries for %d records", aql.Name(t.Indexes[i].Name), aql.Name(t.Name), m, n)
			}
		}
		if err != nil {
			return fmt.Errorf("%w: %v", engine.ErrCorrupt, err)
		}
	}
	return nil
}
