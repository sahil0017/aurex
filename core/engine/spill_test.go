package engine

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/core/vfs"
)

// noneSetAside checks that no transaction has left a file.
func noneSetAside(t testing.TB, fs vfs.FS) {
	t.Helper()
	names, err := fs.List("/db")
	must(t, err)
	for _, n := range names {
		if strings.HasPrefix(n, spillPrefix) {
			t.Errorf("%s was left", n)
		}
	}
}

// The same power cuts as for other transactions, when hardly any page stays in memory.
func TestCrashAtEveryOperationSpilling(t *testing.T) {
	o := crashOptions
	o.TxPages = 2
	crashEverywhere(t, o)
}

func TestCrashAtEveryOperationSpillingEncrypted(t *testing.T) {
	o := crashOptions
	o.TxPages, o.Key = 2, bytes.Repeat([]byte{1}, vfs.KeySize)
	crashEverywhere(t, o)
}

// Whatever a transaction does, setting pages aside changes nothing that it or others see:
// with scans during changes, delayed writes, sketches, readers and rollbacks.
func TestSpillAgainstModel(t *testing.T) {
	for seed := range int64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewSource(seed))
			fs := vfs.NewMem()
			o := Options{PageSize: 4096, CachePages: 8, CheckpointBytes: 300 << 10, TxPages: 1 + int(seed)*3}
			db := openMem(t, fs, o)
			now := model{}
			must(t, db.Update(func(tx *Tx) error { _, err := tx.CreateCollection("c"); return err }))
			spilled := 0
			for i := range 40 {
				var reader *Tx
				before := now.clone()
				if i%3 == 0 {
					var err error
					reader, err = db.Begin(false)
					must(t, err)
				}
				begin := func() (*Tx, error) { return db.Begin(true) }
				if i%5 == 4 {
					begin = db.Sketch
				}
				tx, err := begin()
				must(t, err)
				next := now.clone()
				c, err := tx.Collection("c")
				must(t, err)
				for j := range 150 {
					must(t, mutate(c, next, rng, 4096, 600))
					if j%50 == 49 {
						got, err := dump(tx, "c")
						must(t, err)
						if !same(got, next) {
							t.Fatalf("transaction %d sees something else than it wrote", i)
						}
					}
				}
				// Change each record while passing over it.
				must(t, c.Scan(nil, nil, func(k, v []byte) error {
					if rng.Intn(4) > 0 {
						return nil
					}
					next[string(k)] = "x"
					return c.Put(k, []byte("x"))
				}))
				_, err = tx.Check()
				must(t, err)
				if tx.spill != nil {
					spilled++
				}
				if !tx.latest() || i%7 == 6 {
					tx.Rollback()
				} else {
					must(t, tx.Commit())
					now = next
				}
				if reader != nil {
					got, err := dump(reader, "c")
					must(t, err)
					if !same(got, before) {
						t.Fatalf("a reader saw transaction %d, which began later", i)
					}
					reader.Rollback()
				}
				noneSetAside(t, fs)
				must(t, db.View(func(tx *Tx) error {
					got, err := dump(tx, "c")
					if err == nil && !same(got, now) {
						err = fmt.Errorf("after transaction %d the database holds something else", i)
					}
					return err
				}))
			}
			if spilled < 30 {
				t.Errorf("only %d transactions set pages aside", spilled)
			}
			must(t, db.Close())
			db = openMem(t, fs, o)
			check(t, db)
			must(t, db.Close())
		})
	}
}

// A commit too large to write at once is all there after a crash, or not at all.
func TestCrashDuringLargeCommit(t *testing.T) {
	o := Options{PageSize: 32768, CachePages: 40, TxPages: 50, CheckpointBytes: 1 << 30}
	const n = 450 // of 20 kB, so 9 MB of values
	attempt := func(fs *vfs.MemFS) error {
		o.FS = fs
		db, err := Open("/db", o)
		if err != nil {
			return err
		}
		defer db.Close()
		return db.Update(func(tx *Tx) error {
			c, err := tx.CreateCollection("c")
			for i := range n {
				if err == nil {
					err = c.Put(fmt.Appendf(nil, "%04d", i), bytes.Repeat([]byte{byte(i)}, 20_000))
				}
			}
			return err
		})
	}
	probe := vfs.NewMem()
	must(t, attempt(probe))
	total := probe.Ops()
	saved, lost := 0, 0
	// Most operations only set pages aside or bring the data file up to date.
	step := max(1, total/60)
	if testing.Short() {
		step = max(1, total/12)
	}
	for at := 1; at <= total; at += step {
		fs := vfs.NewMem()
		fs.CrashAt(at)
		err := attempt(fs)
		fs = fs.AfterCrash(rand.New(rand.NewSource(int64(at))))
		db := openMem(t, fs, o)
		noneSetAside(t, fs)
		r := check(t, db)
		switch {
		case r.Records == n:
			saved++
		case r.Records == 0 && err != nil:
			lost++
		default:
			t.Fatalf("crash at %d of %d: %d records are left, after %v", at, total, r.Records, err)
		}
		must(t, db.Close())
	}
	t.Logf("%d operations; saved %d times, lost %d", total, saved, lost)
	if saved == 0 || lost == 0 {
		t.Error("the test did not reach both cases")
	}
}

// If pages cannot be set aside, the transaction fails and the database goes on.
func TestSpillFails(t *testing.T) {
	fs := &fullFS{FS: vfs.NewMem()}
	db := openMem(t, fs, Options{PageSize: 4096, TxPages: 4})
	defer db.Close()
	fill := func(n int) error {
		return db.Update(func(tx *Tx) error {
			c, err := tx.CreateCollection(fmt.Sprint(n))
			for i := range n {
				if err == nil {
					err = c.Put(fmt.Appendf(nil, "%04d", i), make([]byte, 900))
				}
			}
			return err
		})
	}
	fs.full = true
	wantErr(t, fill(100), errFull)
	must(t, fill(2))
	fs.full = false
	must(t, fill(100))
	noneSetAside(t, fs)
	if r := check(t, db); r.Records != 102 {
		t.Errorf("%d records", r.Records)
	}
}

var errFull = errors.New("no space left")

// fullFS refuses to write pages set aside.
type fullFS struct {
	vfs.FS
	full bool
}

func (f *fullFS) Create(path string) (vfs.File, error) {
	x, err := f.FS.Create(path)
	if err == nil && strings.Contains(path, spillPrefix) {
		x = fullFile{x, f}
	}
	return x, err
}

type fullFile struct {
	vfs.File
	fs *fullFS
}

func (f fullFile) WriteAt(b []byte, off int64) (int, error) {
	if f.fs.full {
		return 0, errFull
	}
	return f.File.WriteAt(b, off)
}
