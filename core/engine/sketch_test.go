package engine

import (
	"math/rand"
	"testing"

	"github.com/sahil0017/aurex/core/vfs"
)

// A sketch sees the moment it began, plus its own changes, whatever others commit.
func TestSketch(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	db := openMem(t, vfs.NewMem(), Options{PageSize: 4096, CachePages: 24, CheckpointBytes: 100 << 10})
	base := model{}
	change := func(tx *Tx, m model, n int) {
		c, err := tx.Collection("a")
		must(t, err)
		for range n {
			must(t, mutate(c, m, rng, 4096, 500))
		}
	}
	must(t, db.Update(func(tx *Tx) error {
		_, err := tx.CreateCollection("a")
		must(t, err)
		change(tx, base, 500)
		return nil
	}))
	copyOf := func(m model) model {
		out := model{}
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	type open struct {
		tx *Tx
		m  model
	}
	var all []open
	for round := range 60 {
		tx, err := db.Sketch()
		must(t, err)
		all = append(all, open{tx, copyOf(base)})
		must(t, db.Update(func(tx *Tx) error { change(tx, base, 30); return nil }))
		for _, o := range all {
			change(o.tx, o.m, 10)
		}
		if round%7 == 0 {
			for _, o := range all {
				got, err := dump(o.tx, "a")
				must(t, err)
				if !same(got, o.m) {
					t.Fatal("a sketch saw something else")
				}
				_, err = o.tx.Check()
				must(t, err)
			}
			wantErr(t, all[0].tx.Commit(), ErrReadOnly)
			for _, o := range all[1:] {
				o.tx.Rollback()
			}
			all = nil
		}
	}
	for _, o := range all {
		o.tx.Rollback()
	}
	must(t, db.View(func(tx *Tx) error {
		got, err := dump(tx, "a")
		must(t, err)
		if !same(got, base) {
			t.Fatal("a sketch changed the database")
		}
		return nil
	}))
	check(t, db)
	must(t, db.Close())
}
