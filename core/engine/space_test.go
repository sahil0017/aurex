package engine

import (
	"errors"
	"slices"
	"testing"

	"github.com/sahil0017/aurex/core/vfs"
)

func TestSpaces(t *testing.T) {
	fs := vfs.NewMem()
	db := openMem(t, fs, Options{})
	in := []*DB{db, db.Space("a"), db.Space("ab")}
	put := func(d *DB, v string) error {
		return d.Update(func(tx *Tx) error {
			c, err := tx.CreateCollection("things")
			if err != nil {
				return err
			}
			return c.PutLater([]byte("k"), []byte(v))
		})
	}
	get := func(tx *Tx) string {
		c, err := tx.Collection("things")
		if err != nil {
			return err.Error()
		}
		v, _ := c.Get([]byte("k"))
		return string(v)
	}
	values := []string{"root", "one", "two"}
	for i, d := range in {
		must(t, put(d, values[i]))
		if err := put(d, "x"); !errors.Is(err, ErrCollectionExists) {
			t.Error(err)
		}
	}
	look := func() {
		t.Helper()
		for i, d := range in {
			must(t, d.View(func(tx *Tx) error {
				if s := tx.Shared(); s == nil {
					t.Error("nothing shared")
				} else if v, _ := s.LoadOrStore("mine", i); v != i {
					t.Error("shared with another space")
				}
				names, err := tx.Collections()
				if !slices.Equal(names, []string{"things"}) || get(tx) != values[i] {
					t.Error(i, names, get(tx))
				}
				return err
			}))
		}
	}
	look()

	// One transaction can go from one to another, with what it has not yet written.
	must(t, db.Update(func(tx *Tx) error {
		c, err := tx.Collection("things")
		must(t, err)
		must(t, c.PutLater([]byte("k"), []byte("changed")))
		must(t, tx.Within("a", func() error {
			if get(tx) != "one" {
				t.Error("saw", get(tx))
			}
			c, err := tx.Collection("things")
			must(t, err)
			must(t, c.PutLater([]byte("k"), []byte("ONE")))
			return tx.Within("", func() error {
				if get(tx) != "changed" {
					t.Error("saw", get(tx))
				}
				return nil
			})
		}))
		if get(tx) != "changed" {
			t.Error("saw", get(tx))
		}
		return nil
	}))
	values[0], values[1] = "changed", "ONE"
	look()
	check(t, db)

	must(t, db.Close())
	if _, _, err := Compact("/db", Options{FS: fs}); err != nil {
		t.Fatal(err)
	}
	db = openMem(t, fs, Options{})
	in = []*DB{db, db.Space("a"), db.Space("ab")}
	look()

	must(t, db.Update(func(tx *Tx) error {
		if tx.DropSpace("") == nil {
			t.Error("dropped everything")
		}
		return tx.DropSpace("a")
	}))
	must(t, in[1].View(func(tx *Tx) error {
		if names, err := tx.Collections(); err != nil || len(names) > 0 {
			t.Error(names, err)
		}
		return nil
	}))
	in, values = []*DB{db, in[2]}, []string{"changed", "two"}
	look()
	check(t, db)
}
