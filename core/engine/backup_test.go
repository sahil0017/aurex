package engine

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sahil0017/aurex/core/vfs"
)

// Each transaction keeps a[i] and b[i] equal, so a copy made of two moments shows.
func TestBackupDuringWrites(t *testing.T) {
	key, other := bytes.Repeat([]byte{1}, vfs.KeySize), bytes.Repeat([]byte{2}, vfs.KeySize)
	for name, c := range map[string]struct{ from, give, need []byte }{
		"plain":           {nil, nil, nil},
		"encrypted":       {key, nil, key},
		"becomes private": {nil, key, key},
		"new key":         {key, other, other},
		"becomes plain":   {key, []byte{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			fs := vfs.NewMem()
			db := openMem(t, fs, Options{PageSize: 4096, CachePages: 16, CheckpointBytes: 200 << 10, Key: c.from})
			put := func(n int) {
				must(t, db.Update(func(tx *Tx) error {
					for _, name := range []string{"a", "b"} {
						c, err := tx.Collection(name)
						if errors.Is(err, ErrNoCollection) {
							c, err = tx.CreateCollection(name)
						}
						must(t, err)
						for i := range 40 {
							must(t, c.Put(fmt.Append(nil, (n*7+i)%900), fmt.Append(nil, n, bytes.Repeat([]byte{'x'}, 100))))
						}
						if n%5 == 4 { // free some pages
							must(t, tx.DropCollection(name))
							_, err = tx.CreateCollection(name)
							must(t, err)
						}
					}
					return nil
				}))
			}
			for n := range 30 {
				put(n)
			}
			stop := make(chan struct{})
			var wg sync.WaitGroup
			wg.Go(func() {
				for n := 30; ; n++ {
					select {
					case <-stop:
						return
					default:
						put(n)
					}
				}
			})
			for i := range 8 {
				dir := fmt.Sprintf("/copy%d", i)
				var want model
				must(t, db.View(func(tx *Tx) (err error) {
					want, err = dump(tx, "a")
					must(t, err)
					_, err = tx.Backup(dir, c.give)
					return err
				}))
				if err := db.View(func(tx *Tx) error { _, err := tx.Backup(dir, c.give); return err }); err == nil {
					t.Fatal("wrote over a backup")
				}
				copied, err := Open(dir, Options{FS: fs, Key: c.need})
				must(t, err)
				check(t, copied)
				must(t, copied.View(func(tx *Tx) error {
					a, err := dump(tx, "a")
					must(t, err)
					b, err := dump(tx, "b")
					must(t, err)
					if !same(a, want) || !same(b, want) {
						t.Fatal("the copy is not what the transaction saw")
					}
					return nil
				}))
				must(t, copied.Update(func(tx *Tx) error { _, err := tx.CreateCollection("more"); return err }))
				must(t, copied.Close())
				copied, err = Open(dir, Options{FS: fs, Key: c.need})
				must(t, err)
				check(t, copied)
				must(t, copied.Close())
			}
			close(stop)
			wg.Wait()
			must(t, db.Close())
		})
	}
}

func TestInterruptedBackupIsRefused(t *testing.T) {
	base := vfs.NewMem()
	db := openMem(t, base, Options{PageSize: 4096})
	must(t, db.Update(func(tx *Tx) error { _, err := tx.CreateCollection("a"); return err }))
	refused, whole := 0, 0
	for at := 1; at < 40; at++ {
		disk := vfs.NewMem()
		disk.CrashAt(at)
		db.base = disk
		err := db.View(func(tx *Tx) error { _, err := tx.Backup("/copy", nil); return err })
		after := disk.AfterCrash(rand.New(rand.NewSource(int64(at))))
		names, _ := after.List("/copy")
		found := false
		for _, n := range names {
			found = found || n == dataName
		}
		if err == nil && !found {
			t.Fatal("a finished backup was lost")
		}
		if !found {
			refused++
			continue
		}
		whole++
		copied, err := Open("/copy", Options{FS: after})
		must(t, err)
		check(t, copied)
		copied.Close()
	}
	if refused == 0 || whole == 0 {
		t.Fatal(refused, whole)
	}
	db.base = base
	must(t, db.Close())
}

func TestEncryptionOnRealDisk(t *testing.T) {
	dir, key := t.TempDir(), bytes.Repeat([]byte{1}, vfs.KeySize)
	secret := []byte("a very recognisable secret")
	fill := func(path string, key []byte) {
		db, err := Open(path, Options{Key: key})
		must(t, err)
		must(t, db.Update(func(tx *Tx) error {
			c, err := tx.CreateCollection("recognisable")
			must(t, err)
			return c.Put([]byte("k"), secret)
		}))
		must(t, db.Checkpoint())
		must(t, db.Update(func(tx *Tx) error { // in the log only
			c, _ := tx.Collection("recognisable")
			return c.Put([]byte("k2"), secret)
		}))
		found := false
		must(t, filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			found = found || bytes.Contains(b, []byte("recognisable"))
			return err
		}))
		if found != (key == nil) {
			t.Fatalf("readable on disk: %v", found)
		}
		must(t, db.Close())
	}
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	fill(a, key)
	fill(b, nil)
	for _, c := range []struct {
		path string
		key  []byte
		want error
	}{
		{a, nil, vfs.ErrNoKey}, {a, make([]byte, vfs.KeySize), vfs.ErrBadKey}, {b, key, vfs.ErrPlain}, {a, key, nil}, {b, nil, nil},
	} {
		db, err := Open(c.path, Options{Key: c.key})
		if !errors.Is(err, c.want) {
			t.Fatalf("got %v, want %v", err, c.want)
		}
		if err == nil {
			check(t, db)
			must(t, db.Close())
		}
	}
	if _, err := Open(a, Options{Key: key[:5]}); err == nil {
		t.Fatal("accepted a short key")
	}
}
