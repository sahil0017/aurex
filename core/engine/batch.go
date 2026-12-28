package engine

import "sync"

const maxBatchSize = 128

type batchCall struct {
	fn  func(*Tx) error
	err chan error
}

// batcher coalesces concurrent DB.Batch calls into a single write transaction
// and a single WAL fsync. There is no background goroutine: the first caller
// acts as leader while any callers arriving during its commit coalesce into
// the next wave.
type batcher struct {
	db      *DB
	mu      sync.Mutex
	running bool
	pending []batchCall
}

func newBatcher(db *DB) *batcher {
	return &batcher{db: db}
}

// Batch executes fn as part of a durable write transaction, coalescing
// concurrent Batch callers into a single WAL fsync for higher write throughput.
//
// If any function in a coalesced batch returns an error, the combined
// transaction is rolled back and each caller is retried individually so that
// one failing call never aborts another. Therefore, fn must be idempotent.
func (db *DB) Batch(fn func(*Tx) error) error {
	if db.space != "" {
		return db.Update(fn) // the others may be of another space
	}
	ch := make(chan error, 1)
	b := db.batcher

	b.mu.Lock()
	b.pending = append(b.pending, batchCall{fn: fn, err: ch})
	if b.running {
		b.mu.Unlock()
		return <-ch
	}
	b.running = true
	b.mu.Unlock()

	for {
		b.mu.Lock()
		if len(b.pending) == 0 {
			b.running = false
			b.mu.Unlock()
			break
		}
		n := min(len(b.pending), maxBatchSize)
		wave := make([]batchCall, n)
		copy(wave, b.pending[:n])
		copy(b.pending, b.pending[n:])
		b.pending = b.pending[:len(b.pending)-n]
		b.mu.Unlock()

		b.runWave(wave)
	}
	return <-ch
}

func (b *batcher) runWave(wave []batchCall) {
	if len(wave) == 1 {
		wave[0].err <- b.db.Update(wave[0].fn)
		return
	}

	var failedIdx = -1
	err := b.db.Update(func(tx *Tx) error {
		for i, c := range wave {
			if err := c.fn(tx); err != nil {
				failedIdx = i
				return err
			}
		}
		return nil
	})
	if err == nil {
		for _, c := range wave {
			c.err <- nil
		}
		return
	}
	if failedIdx == -1 {
		// Begin or Commit failed (e.g. ErrClosed / ErrFailed); propagate to all.
		for _, c := range wave {
			c.err <- err
		}
		return
	}
	// At least one fn returned an error; retry each call individually so
	// innocent callers in the wave still succeed.
	for _, c := range wave {
		c.err <- b.db.Update(c.fn)
	}
}
