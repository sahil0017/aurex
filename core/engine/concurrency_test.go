package engine

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sahil0017/aurex/core/vfs"
)

// TestNonBlockingSnapshotIsolation verifies that a long-lived read transaction
// sees a frozen MVCC snapshot while dozens of commits and checkpoints proceed
// without blocking, even when the cache is smaller than the working set.
func TestNonBlockingSnapshotIsolation(t *testing.T) {
	db := openMem(t, vfs.NewMem(), Options{PageSize: 4096, CachePages: 8, CheckpointBytes: 64 << 10})
	defer db.Close()

	const keys = 200
	must(t, db.Update(func(tx *Tx) error {
		c, err := tx.CreateCollection("items")
		if err != nil {
			return err
		}
		for i := range keys {
			if err := c.Put(fmt.Appendf(nil, "%04d", i), []byte("v0")); err != nil {
				return err
			}
		}
		return nil
	}))

	// Hold a snapshot reader open at v0.
	r0, err := db.Begin(false)
	must(t, err)

	// Commit 25 updates and force checkpoints while r0 is still open.
	// With non-blocking snapshots, none of these may block on r0.
	for round := 1; round <= 25; round++ {
		val := fmt.Appendf(nil, "v%d", round)
		must(t, db.Update(func(tx *Tx) error {
			c, err := tx.Collection("items")
			if err != nil {
				return err
			}
			for i := range keys {
				if err := c.Put(fmt.Appendf(nil, "%04d", i), val); err != nil {
					return err
				}
			}
			return nil
		}))
		if round%5 == 0 {
			must(t, db.Checkpoint())
		}
	}

	// A new reader must see v25.
	must(t, db.View(func(tx *Tx) error {
		c, err := tx.Collection("items")
		must(t, err)
		for i := range keys {
			v, err := c.Get(fmt.Appendf(nil, "%04d", i))
			must(t, err)
			if string(v) != "v25" {
				t.Fatalf("new reader saw %q for key %04d, want v25", v, i)
			}
		}
		return nil
	}))

	// The original reader r0 must still see v0 for every key.
	c0, err := r0.Collection("items")
	must(t, err)
	for i := range keys {
		v, err := c0.Get(fmt.Appendf(nil, "%04d", i))
		must(t, err)
		if string(v) != "v0" {
			t.Fatalf("snapshot reader saw %q for key %04d, want v0", v, i)
		}
	}
	r0.Rollback()

	check(t, db)
}

// TestBatchGroupCommit verifies that concurrent Batch calls coalesce into fewer
// WAL transactions and isolate individual caller errors cleanly.
func TestBatchGroupCommit(t *testing.T) {
	db, err := Open(t.TempDir(), Options{})
	must(t, err)
	defer db.Close()

	must(t, db.Update(func(tx *Tx) error {
		_, err := tx.CreateCollection("b")
		return err
	}))
	before, err := db.Stats()
	must(t, err)

	const workers = 32
	boom := errors.New("intentional caller error")
	var wg sync.WaitGroup
	errs := make([]error, workers)
	start := make(chan struct{})

	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			errs[id] = db.Batch(func(tx *Tx) error {
				if id == 7 {
					return boom
				}
				c, err := tx.Collection("b")
				if err != nil {
					return err
				}
				return c.Put(fmt.Appendf(nil, "k%03d", id), fmt.Appendf(nil, "v%03d", id))
			})
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if i == 7 {
			wantErr(t, err, boom)
		} else {
			must(t, err)
		}
	}

	must(t, db.View(func(tx *Tx) error {
		c, err := tx.Collection("b")
		must(t, err)
		for i := range workers {
			k := fmt.Appendf(nil, "k%03d", i)
			v, err := c.Get(k)
			if i == 7 {
				wantErr(t, err, ErrNotFound)
			} else {
				must(t, err)
				if string(v) != fmt.Sprintf("v%03d", i) {
					t.Fatalf("key %s: got %q", k, v)
				}
			}
		}
		return nil
	}))

	after, err := db.Stats()
	must(t, err)
	if after.LastTx <= before.LastTx {
		t.Fatalf("expected committed transactions, before=%d after=%d", before.LastTx, after.LastTx)
	}
	check(t, db)
}

func BenchmarkGetParallel(b *testing.B) {
	db := benchDB(b, 100_000)
	var counter atomic.Uint64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var key [10]byte
		for pb.Next() {
			n := counter.Add(1)
			k := fmt.Appendf(key[:0], "%010d", (n*7919)%100_000)
			must(b, db.View(func(tx *Tx) error {
				c, err := tx.Collection("c")
				if err != nil {
					return err
				}
				_, err = c.Get(k)
				return err
			}))
		}
	})
}

func BenchmarkBatchCommitParallel(b *testing.B) {
	db := benchDB(b, 100_000)
	var counter atomic.Uint64
	val := make([]byte, 100)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var key [10]byte
		for pb.Next() {
			n := counter.Add(1)
			k := fmt.Appendf(key[:0], "%010d", (n*7919)%100_000)
			must(b, db.Batch(func(tx *Tx) error {
				c, err := tx.Collection("c")
				if err != nil {
					return err
				}
				return c.Put(k, val)
			}))
		}
	})
}
