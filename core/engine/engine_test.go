package engine

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/vfs"
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantErr(t testing.TB, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got error %v, want %v", err, want)
	}
}

func openMem(t testing.TB, fs vfs.FS, o Options) *DB {
	t.Helper()
	o.FS = fs
	db, err := Open("/db", o)
	must(t, err)
	return db
}

func check(t testing.TB, db *DB) Report {
	t.Helper()
	var r Report
	must(t, db.View(func(tx *Tx) (err error) { r, err = tx.Check(); return }))
	return r
}

func TestCRUDOnRealDisk(t *testing.T) {
	dir := t.TempDir() + "/new/db"
	db, err := Open(dir, Options{})
	must(t, err)
	if _, err := Open(dir, Options{}); err == nil {
		t.Fatal("second open of a live database succeeded")
	}
	k, v := []byte("k"), []byte("v")
	must(t, db.Update(func(tx *Tx) error {
		c, err := tx.CreateCollection("a")
		must(t, err)
		wantErr(t, c.Update(k, v), ErrNotFound)
		wantErr(t, c.Delete(k), ErrNotFound)
		must(t, c.Insert(k, v))
		wantErr(t, c.Insert(k, v), ErrExists)
		must(t, c.Update(k, []byte("v2")))
		wantErr(t, c.Put(nil, v), ErrKeySize)
		wantErr(t, c.Put(make([]byte, 1025), v), ErrKeySize)
		must(t, c.Put(make([]byte, 1024), v))
		must(t, c.Put([]byte("empty"), nil))
		_, err = tx.CreateCollection("a")
		wantErr(t, err, ErrCollectionExists)
		return nil // earlier rejected calls must not prevent the commit
	}))
	must(t, db.Close())
	wantErr(t, db.Close(), ErrClosed)
	wantErr(t, db.View(func(*Tx) error { return nil }), ErrClosed)

	if _, err := Open(dir, Options{PageSize: 4096}); err == nil {
		t.Fatal("opened with the wrong page size")
	}
	db, err = Open(dir, Options{})
	must(t, err)
	defer db.Close()
	must(t, db.View(func(tx *Tx) error {
		c, err := tx.Collection("a")
		must(t, err)
		got, err := c.Get(k)
		must(t, err)
		if string(got) != "v2" {
			t.Fatalf("got %q", got)
		}
		wantErr(t, c.Put(k, v), ErrReadOnly)
		_, err = tx.Collection("b")
		wantErr(t, err, ErrNoCollection)
		return nil
	}))
	check(t, db)
}

func TestRollbackLeavesNoTrace(t *testing.T) {
	db := openMem(t, vfs.NewMem(), Options{PageSize: 4096})
	defer db.Close()
	must(t, db.Update(func(tx *Tx) error { _, err := tx.CreateCollection("a"); return err }))
	before, _ := db.Stats()
	boom := errors.New("boom")
	wantErr(t, db.Update(func(tx *Tx) error {
		c, _ := tx.Collection("a")
		for i := range 1000 {
			must(t, c.Put(fmt.Append(nil, i), make([]byte, 100)))
		}
		return boom
	}), boom)
	after, _ := db.Stats()
	if before.Pages != after.Pages || before.LastTx != after.LastTx {
		t.Fatalf("before %+v after %+v", before, after)
	}
	if r := check(t, db); r.Records != 0 {
		t.Fatalf("%d records", r.Records)
	}
}

func TestDroppedCollectionHandle(t *testing.T) {
	db := openMem(t, vfs.NewMem(), Options{})
	defer db.Close()
	must(t, db.Update(func(tx *Tx) error {
		c, err := tx.CreateCollection("a")
		must(t, err)
		must(t, c.Put([]byte("1"), nil))
		must(t, c.Put([]byte("2"), nil))
		wantErr(t, c.Scan(nil, nil, func(_, _ []byte) error { return tx.DropCollection("a") }), ErrNoCollection)
		wantErr(t, c.Put([]byte("k"), nil), ErrNoCollection)
		return nil
	}))
	check(t, db)
}

type model map[string]string

func (m model) clone() model {
	out := make(model, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func dump(tx *Tx, name string) (model, error) {
	c, err := tx.Collection(name)
	if errors.Is(err, ErrNoCollection) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m, prev := model{}, []byte(nil)
	err = c.Scan(nil, nil, func(k, v []byte) error {
		if bytes.Compare(prev, k) >= 0 {
			return fmt.Errorf("scan out of order")
		}
		prev = k
		m[string(k)] = string(v)
		return nil
	})
	if err != nil {
		return m, err
	}
	n := 0
	err = c.Each(nil, nil, func(k, v []byte) error {
		n++
		if w, ok := m[string(k)]; !ok || w != string(v) {
			return fmt.Errorf("Each and Scan differ at %q", k)
		}
		if got, err := c.Look(k); err != nil || !bytes.Equal(got, v) {
			return fmt.Errorf("Look differs at %q: %v", k, err)
		}
		return nil
	})
	if err == nil && n != len(m) {
		err = fmt.Errorf("Each visited %d of %d", n, len(m))
	}
	return m, err
}

func same(a, b model) bool {
	if len(a) != len(b) || (a == nil) != (b == nil) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || v != w {
			return false
		}
	}
	return true
}

// mutate applies one random operation, or a run of writes to do later, to both the
// collection and the model.
func mutate(c *Collection, m model, rng *rand.Rand, pageSize, keys int) error {
	if rng.Intn(12) == 0 { // fewer for small collections, whose crash tests repeat everything
		for range rng.Intn(min(60, keys/20)) {
			if err := mutateOnce(c, m, rng, pageSize, keys, true); err != nil {
				return err
			}
		}
		return nil
	}
	return mutateOnce(c, m, rng, pageSize, keys, false)
}

func mutateOnce(c *Collection, m model, rng *rand.Rand, pageSize, keys int, later bool) error {
	n := rng.Intn(keys)
	// Key length depends on n only, and varies up to the maximum.
	k := fmt.Sprintf("%06d", n*7919%keys)
	if n%5 == 0 {
		k += string(bytes.Repeat([]byte{'x'}, pageSize/8-len(k)))
	}
	if !later && rng.Intn(100) < 45 {
		err := c.Delete([]byte(k))
		if _, ok := m[k]; !ok && errors.Is(err, ErrNotFound) {
			return nil
		}
		delete(m, k)
		return err
	}
	size := rng.Intn(60)
	switch rng.Intn(12) {
	case 0:
		size = rng.Intn(pageSize * 3) // overflow chains
	case 1:
		size = rng.Intn(pageSize / 3) // around the inline limit
	}
	v := make([]byte, size)
	rng.Read(v)
	_, exists := m[k]
	switch {
	case later:
		m[k] = string(v)
		return c.PutLater([]byte(k), v)
	case rng.Intn(4) == 0:
		if err := c.Insert([]byte(k), v); exists && errors.Is(err, ErrExists) {
			return nil
		} else if exists || err != nil {
			return fmt.Errorf("inserting a key that exists (%v): %v", exists, err)
		}
	case rng.Intn(4) == 0:
		if err := c.Update([]byte(k), v); !exists && errors.Is(err, ErrNotFound) {
			return nil
		} else if !exists || err != nil {
			return fmt.Errorf("updating a key that exists (%v): %v", exists, err)
		}
	default:
		m[k] = string(v)
		return c.Put([]byte(k), v)
	}
	m[k] = string(v)
	return nil
}

// Random operations match a map, across page sizes, a tiny cache, frequent
// checkpoints, rollbacks and reopening; no pages leak.
func TestRandomAgainstModel(t *testing.T) {
	for _, ps := range []int{4096, 8192, 32768} {
		t.Run(fmt.Sprint(ps), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewSource(int64(ps)))
			fs := vfs.NewMem()
			o := Options{PageSize: ps, CachePages: 8, CheckpointBytes: int64(ps) * 50}
			db := openMem(t, fs, o)
			must(t, db.Update(func(tx *Tx) error { _, err := tx.CreateCollection("c"); return err }))
			m := model{}
			for round := range 400 {
				next, abort := m.clone(), errors.New("abort")
				err := db.Update(func(tx *Tx) error {
					c, err := tx.Collection("c")
					must(t, err)
					for range rng.Intn(60) {
						must(t, mutate(c, next, rng, ps, 1500))
					}
					if rng.Intn(2) == 0 { // reading writes what waits; otherwise committing must
						got, err := dump(tx, "c")
						must(t, err)
						if !same(got, next) {
							t.Fatal("transaction does not see its own changes")
						}
					}
					if rng.Intn(5) == 0 {
						return abort
					}
					return nil
				})
				if err == nil {
					m = next
				} else {
					wantErr(t, err, abort)
				}
				if round%20 == 0 {
					must(t, db.Close())
					db = openMem(t, fs, o)
				}
				check(t, db)
				must(t, db.View(func(tx *Tx) error {
					got, err := dump(tx, "c")
					must(t, err)
					if !same(got, m) {
						t.Fatal("what was committed is not what was written")
					}
					return nil
				}))
			}
			// Point and range reads.
			must(t, db.View(func(tx *Tx) error {
				c, _ := tx.Collection("c")
				var keys []string
				for k, v := range m {
					keys = append(keys, k)
					got, err := c.Get([]byte(k))
					must(t, err)
					if string(got) != v {
						t.Fatal("wrong value")
					}
				}
				sort.Strings(keys)
				lo, hi := len(keys)/4, len(keys)/2
				i := lo
				must(t, c.Scan([]byte(keys[lo]), []byte(keys[hi]), func(k, _ []byte) error {
					if string(k) != keys[i] {
						t.Fatal("range scan mismatch")
					}
					i++
					return nil
				}))
				if i != hi {
					t.Fatalf("range scan stopped at %d, want %d", i, hi)
				}
				return nil
			}))
			// Deleting while scanning visits everything and gives all space back.
			must(t, db.Update(func(tx *Tx) error {
				c, _ := tx.Collection("c")
				n := 0
				must(t, c.Scan(nil, nil, func(k, _ []byte) error { n++; return c.Delete(k) }))
				if n != len(m) {
					t.Fatalf("visited %d of %d", n, len(m))
				}
				return nil
			}))
			if r := check(t, db); r.Records != 0 || r.Pages-r.FreePages != 3 {
				t.Fatalf("after deleting everything: %+v", r) // meta, catalog, root
			}
			must(t, db.Close())
		})
	}
}

// workload runs transactions until one fails. It returns the last state known to
// be committed and the state the failed commit was trying to reach.
func workload(db *DB, start model, seed int64, txs int) (committed, attempted model) {
	rng := rand.New(rand.NewSource(seed))
	committed = start
	for i := range txs {
		var next model
		err := db.Update(func(tx *Tx) error {
			if i%9 == 8 && committed != nil { // recycle a whole tree at once
				next = nil
				return tx.DropCollection("c")
			}
			c, err := tx.Collection("c")
			next = committed.clone()
			if errors.Is(err, ErrNoCollection) {
				c, err = tx.CreateCollection("c")
			}
			if err != nil {
				return err
			}
			for range rng.Intn(25) {
				if err := mutate(c, next, rng, 4096, 200); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return committed, next
		}
		committed = next
	}
	return committed, committed
}

var crashOptions = Options{PageSize: 4096, CachePages: 6, CheckpointBytes: 100 << 10}

// Cut the power at every single disk operation of a workload, sometimes again
// during recovery, and require exactly the acknowledged state (or, for the
// commit in flight, all of it or none of it).
func TestCrashAtEveryOperation(t *testing.T) { crashEverywhere(t, crashOptions) }

func TestCrashAtEveryOperationEncrypted(t *testing.T) {
	o := crashOptions
	o.Key = bytes.Repeat([]byte{1}, vfs.KeySize)
	crashEverywhere(t, o)
}

func crashEverywhere(t *testing.T, crashOptions Options) {
	seeds, variants, step := 4, 3, 1
	if testing.Short() {
		seeds, variants = 1, 1
		if crashOptions.TxPages > 0 {
			step = 5 // there are more operations, most of them on pages set aside
		}
	}
	for seed := range int64(seeds) {
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			t.Parallel()
			crashes, inFlight, inRecovery := 0, 0, 0
			probe := vfs.NewMem()
			db := openMem(t, probe, crashOptions)
			workload(db, nil, seed, 40)
			db.Close()
			total := probe.Ops()

			for at := 1; at <= total; at += step {
				for v := range int64(variants) {
					rng := rand.New(rand.NewSource(seed<<40 | int64(at)<<8 | v))
					fs := vfs.NewMem()
					fs.CrashAt(at)
					o := crashOptions
					o.FS = fs
					var committed, attempted model
					if db, err := Open("/db", o); err == nil {
						committed, attempted = workload(db, nil, seed, 40)
						db.Close()
					}
					crashes++
					fs = fs.AfterCrash(rng)
					for rng.Intn(2) == 0 { // crash while recovering, perhaps repeatedly
						fs.CrashAt(1 + rng.Intn(12))
						o.FS = fs
						if db, err := Open("/db", o); err == nil {
							db.Close()
						} else {
							inRecovery++
						}
						fs = fs.AfterCrash(rng)
					}
					where := fmt.Sprintf("seed %d, crash at op %d/%d, variant %d", seed, at, total, v)
					o.FS = fs
					db, err := Open("/db", o)
					if err != nil {
						t.Fatalf("%s: recovery failed: %v", where, err)
					}
					var got model
					err = db.View(func(tx *Tx) error {
						if _, err := tx.Check(); err != nil {
							return err
						}
						got, err = dump(tx, "c")
						return err
					})
					if err != nil {
						t.Fatalf("%s: %v", where, err)
					}
					if !same(got, committed) {
						if !same(got, attempted) {
							t.Fatalf("%s: recovered %d records, matching neither the %d committed nor the %d in flight",
								where, len(got), len(committed), len(attempted))
						}
						inFlight++
					}
					// The recovered database must be fully usable.
					want, _ := workload(db, got, seed+100, 5)
					must(t, db.Close())
					db = openMem(t, fs, crashOptions)
					must(t, db.View(func(tx *Tx) error {
						if _, err := tx.Check(); err != nil {
							return err
						}
						got, err := dump(tx, "c")
						if err == nil && !same(got, want) {
							err = fmt.Errorf("%s: writes after recovery were lost", where)
						}
						return err
					}))
					must(t, db.Close())
				}
			}
			t.Logf("%d crashes; %d in-flight commits survived; %d further crashes during recovery", crashes, inFlight, inRecovery)
			if inFlight == 0 || inRecovery == 0 {
				t.Fatal("the test did not reach the interesting cases")
			}
		})
	}
}

func TestFailedSyncStopsDatabase(t *testing.T) {
	fs := vfs.NewMem()
	db := openMem(t, fs, Options{})
	put := func(k string) error {
		return db.Update(func(tx *Tx) error {
			c, err := tx.Collection("c")
			if err != nil {
				return err
			}
			return c.Put([]byte(k), nil)
		})
	}
	must(t, db.Update(func(tx *Tx) error { _, err := tx.CreateCollection("c"); return err }))
	must(t, put("a"))
	bad := errors.New("disk on fire")
	fs.FailSync(bad)
	err := put("b")
	wantErr(t, err, bad)
	wantErr(t, err, ErrFailed)
	fs.FailSync(nil)
	wantErr(t, put("c"), ErrFailed) // a working disk does not undo the failure
	must(t, db.Close())
	db = openMem(t, fs, Options{})
	defer db.Close()
	must(t, put("d"))
	check(t, db)
}

// Damage to acknowledged data must be reported, never silently dropped.
func TestCorruptionIsReported(t *testing.T) {
	setup := func() (*vfs.MemFS, *DB) {
		fs := vfs.NewMem()
		db := openMem(t, fs, Options{PageSize: 4096})
		for i := range 5 {
			must(t, db.Update(func(tx *Tx) error {
				_, err := tx.CreateCollection(fmt.Sprint(i))
				return err
			}))
		}
		return fs, db
	}
	t.Run("log", func(t *testing.T) {
		fs, db := setup()
		_ = db // abandoned without Close, so the log still holds everything
		after := fs.AfterCrash(rand.New(rand.NewSource(1)))
		names, _ := after.List("/db/wal")
		after.Corrupt("/db/wal/"+names[0], 200) // inside the first transaction
		_, err := Open("/db", Options{FS: after})
		wantErr(t, err, ErrCorrupt)
	})
	t.Run("data", func(t *testing.T) {
		fs, db := setup()
		must(t, db.Close())
		fs.Corrupt("/db/data.aurex", 4096+100)
		db = openMem(t, fs, Options{})
		defer db.Close()
		wantErr(t, db.View(func(tx *Tx) error { _, err := tx.Check(); return err }), ErrCorrupt)
	})
	t.Run("missing data file", func(t *testing.T) {
		fs, db := setup()
		must(t, db.Close())
		must(t, fs.Remove("/db/data.aurex"))
		_, err := Open("/db", Options{FS: fs})
		wantErr(t, err, ErrCorrupt)
	})
}

// Readers always see whole transactions. Run with -race.
func TestConcurrentReaders(t *testing.T) {
	db := openMem(t, vfs.NewMem(), Options{PageSize: 4096, CachePages: 5, CheckpointBytes: 200 << 10})
	const keys = 200
	set := func(v string) error {
		return db.Update(func(tx *Tx) error {
			c, err := tx.Collection("c")
			if errors.Is(err, ErrNoCollection) {
				c, err = tx.CreateCollection("c")
			}
			if err != nil {
				return err
			}
			for i := range keys {
				if err := c.Put(fmt.Appendf(nil, "%04d", i), bytes.Repeat([]byte(v), 20)); err != nil {
					return err
				}
			}
			return nil
		})
	}
	must(t, set("0"))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				err := db.View(func(tx *Tx) error {
					m, err := dump(tx, "c")
					if err != nil {
						return err
					}
					seen := map[string]bool{}
					for _, v := range m {
						seen[v] = true
					}
					if len(m) != keys || len(seen) != 1 {
						return fmt.Errorf("saw %d keys and %d versions", len(m), len(seen))
					}
					return nil
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	deadline := time.Now().Add(time.Second)
	for i := 0; time.Now().Before(deadline); i++ {
		must(t, set(fmt.Sprint(i%10)))
	}
	close(stop)
	wg.Wait()
	check(t, db)
	must(t, db.Close())
}

func benchDB(b *testing.B, n int) *DB {
	db, err := Open(b.TempDir(), Options{})
	must(b, err)
	b.Cleanup(func() { db.Close() })
	must(b, db.Update(func(tx *Tx) error {
		c, err := tx.CreateCollection("c")
		must(b, err)
		for i := range n {
			must(b, c.Put(fmt.Appendf(nil, "%010d", i), make([]byte, 100)))
		}
		return nil
	}))
	return db
}

func BenchmarkGet(b *testing.B) {
	db := benchDB(b, 100_000)
	for i := 0; b.Loop(); i++ {
		must(b, db.View(func(tx *Tx) error {
			c, err := tx.Collection("c")
			must(b, err)
			_, err = c.Get(fmt.Appendf(nil, "%010d", i*7919%100_000))
			return err
		}))
	}
}

func BenchmarkDurableCommit(b *testing.B) {
	db := benchDB(b, 100_000)
	for i := 0; b.Loop(); i++ {
		must(b, db.Update(func(tx *Tx) error {
			c, err := tx.Collection("c")
			must(b, err)
			return c.Put(fmt.Appendf(nil, "%010d", i*7919%100_000), make([]byte, 100))
		}))
	}
}

func BenchmarkBulkPut(b *testing.B) {
	db := benchDB(b, 0)
	i := 0
	for b.Loop() {
		must(b, db.Update(func(tx *Tx) error {
			c, err := tx.Collection("c")
			must(b, err)
			for range 1000 {
				i++
				must(b, c.Put(fmt.Appendf(nil, "%010d", i), make([]byte, 100)))
			}
			return nil
		}))
	}
	b.ReportMetric(float64(i)/b.Elapsed().Seconds(), "records/s")
}
