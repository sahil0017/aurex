package engine

import (
	"sync"
	"sync/atomic"
	"unsafe"
)

const snapStripes = 32

type snapStripe struct {
	mu      sync.Mutex
	active  map[uint64]int // snapTx -> active reader count on this stripe
	total   int
	oldest  uint64
	drained chan struct{} // closed when total drops to 0 while closing
	_       [64]byte      // prevent false sharing between stripes
}

// snapshotTracker manages active read snapshots across 32 cache-line-padded
// stripes so concurrent readers never contend on a shared lock or atomic
// counter during Begin(false) / Rollback().
type snapshotTracker struct {
	current atomic.Uint64
	closed  atomic.Bool
	stripes [snapStripes]snapStripe
}

func newSnapshotTracker(initial uint64) *snapshotTracker {
	st := &snapshotTracker{}
	st.current.Store(initial)
	for i := range snapStripes {
		st.stripes[i].active = make(map[uint64]int, 4)
	}
	return st
}

func stripeIndex(tx *Tx) int {
	return int((uintptr(unsafe.Pointer(tx)) >> 6) & (snapStripes - 1))
}

// acquire registers a read transaction on its stripe, failing if the database
// is closed or failed.
func (s *snapshotTracker) acquire(tx *Tx, failed *atomic.Pointer[error]) (uint64, error) {
	st := &s.stripes[stripeIndex(tx)]
	st.mu.Lock()
	if s.closed.Load() {
		st.mu.Unlock()
		return 0, ErrClosed
	}
	if e := failed.Load(); e != nil {
		st.mu.Unlock()
		return 0, *e
	}
	snap := s.current.Load()
	st.active[snap]++
	if st.total == 0 || snap < st.oldest {
		st.oldest = snap
	}
	st.total++
	st.mu.Unlock()
	return snap, nil
}

// release unregisters a read transaction from its stripe. It reports whether the
// stripe's oldest active snapshot advanced (so the caller should prune if the
// pool has retained versions).
func (s *snapshotTracker) release(tx *Tx) (advanced bool) {
	st := &s.stripes[stripeIndex(tx)]
	st.mu.Lock()
	st.total--
	snap := tx.snapTx
	if n := st.active[snap] - 1; n > 0 {
		st.active[snap] = n
		st.mu.Unlock()
		return false
	}
	delete(st.active, snap)
	if st.total == 0 {
		st.oldest = 0
		if st.drained != nil {
			close(st.drained)
			st.drained = nil
		}
		st.mu.Unlock()
		return true
	}
	if snap == st.oldest {
		minTx := ^uint64(0)
		for k := range st.active {
			if k < minTx {
				minTx = k
			}
		}
		st.oldest = minTx
		st.mu.Unlock()
		return true
	}
	st.mu.Unlock()
	return false
}

// globalOldest computes the minimum active snapshot across all stripes, or
// current if no readers are active.
func (s *snapshotTracker) globalOldest() (oldest uint64, hasReaders bool) {
	// Taken first: a reader that starts on a stripe already counted sees this or later.
	oldest = s.current.Load()
	for i := range snapStripes {
		st := &s.stripes[i]
		st.mu.Lock()
		if st.total > 0 {
			hasReaders = true
			oldest = min(oldest, st.oldest)
		}
		st.mu.Unlock()
	}
	return oldest, hasReaders
}

// oldestForInstall returns the watermark to preserve while installing newTx.
// It never exceeds newTx-1 so a reader starting concurrently before publish()
// still sees the pre-commit versions.
func (s *snapshotTracker) oldestForInstall(newTx uint64) uint64 {
	w := newTx - 1
	if oldest, hasReaders := s.globalOldest(); hasReaders && oldest < w {
		return oldest
	}
	return w
}

// publish advances the visible transaction watermark to newTx and reports the
// current safe pruning watermark.
func (s *snapshotTracker) publish(newTx uint64) (oldest uint64, hasOlderReaders bool) {
	s.current.Store(newTx)
	oldest, hasReaders := s.globalOldest()
	if !hasReaders {
		return newTx, false
	}
	return oldest, oldest < newTx
}

// hold keeps readers from starting and ending, if there are none now, until letGo.
// Otherwise it reports false.
func (s *snapshotTracker) hold() bool {
	for i := range snapStripes {
		s.stripes[i].mu.Lock()
		if s.stripes[i].total > 0 {
			for ; i >= 0; i-- {
				s.stripes[i].mu.Unlock()
			}
			return false
		}
	}
	return true
}

func (s *snapshotTracker) letGo() {
	for i := range snapStripes {
		s.stripes[i].mu.Unlock()
	}
}

// closeAndWait prevents any new readers from starting and waits until all
// active readers across every stripe have finished.
func (s *snapshotTracker) closeAndWait() bool {
	if s.closed.Swap(true) {
		return false
	}
	for i := range snapStripes {
		st := &s.stripes[i]
		for {
			st.mu.Lock()
			if st.total == 0 {
				st.mu.Unlock()
				break
			}
			if st.drained == nil {
				st.drained = make(chan struct{})
			}
			ch := st.drained
			st.mu.Unlock()
			<-ch
		}
	}
	return true
}
