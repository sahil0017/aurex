package engine

import (
	"bytes"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/core/vfs"
)

func contents(t *testing.T, db *DB) map[string]model {
	t.Helper()
	out := map[string]model{}
	must(t, db.View(func(tx *Tx) error {
		names, err := tx.Collections()
		must(t, err)
		for _, n := range names {
			out[n], err = dump(tx, n)
			must(t, err)
		}
		return nil
	}))
	return out
}

func sameAll(a, b map[string]model) bool {
	for n := range a {
		if !same(a[n], b[n]) {
			return false
		}
	}
	return len(a) == len(b)
}

// wasteful fills a database in random order and then removes much of it.
func wasteful(t *testing.T, db *DB, n int) {
	rng := rand.New(rand.NewSource(1))
	for _, name := range []string{"a", "b", "empty", "gone"} {
		must(t, db.Update(func(tx *Tx) error {
			c, err := tx.CreateCollection(name)
			must(t, err)
			if name == "empty" {
				return nil
			}
			for range n {
				must(t, c.Put(fmt.Append(nil, rng.Intn(1e6)), bytes.Repeat([]byte{'x'}, rng.Intn(60))))
			}
			return c.Put([]byte("long"), bytes.Repeat([]byte("long"), 9000))
		}))
	}
	must(t, db.Update(func(tx *Tx) error {
		must(t, tx.DropCollection("gone"))
		c, err := tx.Collection("a")
		must(t, err)
		i := 0
		return c.Scan(nil, nil, func(k, _ []byte) error {
			if i++; i%3 == 0 {
				return c.Delete(k)
			}
			return nil
		})
	}))
}

func TestCompact(t *testing.T) {
	key := bytes.Repeat([]byte{1}, vfs.KeySize)
	for name, key := range map[string][]byte{"plain": nil, "encrypted": key} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			o := Options{Key: key, PageSize: 4096}
			db, err := Open(dir, o)
			must(t, err)
			wasteful(t, db, 20_000)
			want := contents(t, db)
			if _, _, err := Compact(dir, o); err == nil {
				t.Fatal("compacted a database that is open")
			}
			must(t, db.Close())
			o.PageSize = 0
			before, after, err := Compact(dir, o)
			must(t, err)
			if after > before*2/3 {
				t.Errorf("%d bytes became %d", before, after)
			}
			for range 2 { // it must stay usable, also after another restart
				db, err = Open(dir, o)
				must(t, err)
				if r := check(t, db); r.FreePages > r.Pages/2 {
					t.Error(r)
				}
				if !sameAll(want, contents(t, db)) {
					t.Fatal("the contents changed")
				}
				must(t, db.Update(func(tx *Tx) error {
					c, err := tx.Collection("b")
					must(t, err)
					for i := range 500 {
						k := fmt.Append(nil, i*17)
						must(t, c.Put(k, k))
						want["b"][string(k)] = string(k)
					}
					return nil
				}))
				must(t, db.Close())
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 3 {
				t.Error("left behind:", left)
			}
		})
	}
}

func TestCrashDuringCompact(t *testing.T) {
	for _, key := range [][]byte{nil, bytes.Repeat([]byte{7}, vfs.KeySize)} {
		o := Options{PageSize: 4096, Key: key}
		var full uint64 // pages before
		start := func() (*vfs.MemFS, map[string]model) {
			fs := vfs.NewMem()
			db := openMem(t, fs, o)
			wasteful(t, db, 300)
			want := contents(t, db)
			st, err := db.Stats()
			must(t, err)
			full = st.Pages
			must(t, db.Close())
			return fs, want
		}
		replaced, kept := 0, 0
		for at := 1; ; at++ {
			fs, want := start()
			fs.CrashAt(at)
			o := o
			o.FS = fs
			_, _, err := Compact("/db", o)
			if err == nil {
				break
			}
			for seed := range int64(6) {
				after := fs.AfterCrash(rand.New(rand.NewSource(seed)))
				db := openMem(t, after, Options{Key: key})
				check(t, db)
				if !sameAll(want, contents(t, db)) {
					t.Fatalf("crash at %d, seed %d: the contents changed", at, seed)
				}
				if s, err := db.Stats(); err != nil {
					t.Fatal(err)
				} else if s.Pages < full {
					replaced++
				} else {
					kept++
				}
				must(t, db.Close())
				if names, _ := after.List("/db/compact"); len(names) > 0 {
					t.Fatal("left behind:", names)
				}
			}
		}
		t.Log("replaced", replaced, "kept", kept)
		if replaced == 0 || kept == 0 {
			t.Error("the crashes did not cover both outcomes")
		}
	}
}

func TestEarlierFormatIsUpgraded(t *testing.T) {
	fs := vfs.NewMem()
	db := openMem(t, fs, Options{})
	wasteful(t, db, 100)
	want := contents(t, db)
	version := func(n uint32) {
		must(t, db.Update(func(tx *Tx) error {
			m, err := pager{tx}.Mut(0)
			must(t, err)
			le.PutUint32(m[metaVersion:], n)
			return nil
		}))
		must(t, db.Close())
	}
	version(1)
	for at := 1; at < 12; at++ { // interrupted at each step
		after := fs.AfterCrash(rand.New(rand.NewSource(1)))
		after.CrashAt(at)
		if d, err := Open("/db", Options{FS: after}); err == nil {
			d.Close()
		}
		again := openMem(t, after.AfterCrash(rand.New(rand.NewSource(int64(at)))), Options{})
		check(t, again)
		must(t, again.Close())
	}
	db = openMem(t, fs, Options{})
	f, err := fs.Open("/db/" + dataName)
	must(t, err)
	b := make([]byte, 100)
	_, err = f.ReadAt(b, 0)
	must(t, err)
	if v := le.Uint32(b[metaVersion:]); v != metaFormat {
		t.Error("the data file says format", v)
	}
	if !sameAll(want, contents(t, db)) {
		t.Error("the contents changed")
	}
	version(metaFormat + 1)
	if _, err := Open("/db", Options{FS: fs}); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("version %d", metaFormat+1)) {
		t.Error("opened a later format:", err)
	}
}
