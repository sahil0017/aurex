package engine

import (
	"sync/atomic"
	"testing"
	"time"
)

// The versions a reader needs are kept, even if it starts while others are being counted
// and a commit is published before the count ends.
func TestReaderStartsWhileCounting(t *testing.T) {
	s := newSnapshotTracker(5)
	last := &s.stripes[snapStripes-1]
	last.mu.Lock()
	oldest := make(chan uint64)
	go func() { o, _ := s.globalOldest(); oldest <- o }()
	time.Sleep(50 * time.Millisecond) // it has counted all but the last
	tx := &Tx{}
	for stripeIndex(tx) == snapStripes-1 {
		tx = &Tx{}
	}
	var failed atomic.Pointer[error]
	snap, err := s.acquire(tx, &failed)
	must(t, err)
	s.current.Store(6)
	last.mu.Unlock()
	if o := <-oldest; o > snap {
		t.Errorf("versions before %d would be dropped, but a reader needs %d", o, snap)
	}
}
