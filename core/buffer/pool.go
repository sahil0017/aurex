// Package buffer caches committed pages with sharded Clock replacement and
// in-memory MVCC snapshot version chains.
//
// Cached pages are immutable: a commit installs new page values rather than
// modifying old ones. Readers therefore need no pins or latches on individual
// pages, and cache hits take only a per-shard shared lock with an atomic
// reference bit.
//
// When a commit updates a page while older read transactions are still active,
// the superseded page version is retained in a lightweight version chain until
// all older readers finish, allowing non-blocking snapshot isolation.
package buffer

import (
	"fmt"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/storage"
)

const numShards = 32

type version struct {
	txID uint64 // transaction that installed this version (0 = initial/pre-history)
	p    page.Page
	prev *version
}

type entry struct {
	id      page.ID
	txID    uint64
	p       page.Page
	dirty   bool
	ref     atomic.Bool
	prev    *version // older versions retained for active snapshot readers
	hasPrev bool     // cached len(prev) > 0 for fast eviction checks
}

type shard struct {
	mu      sync.RWMutex
	entries map[page.ID]*entry
	ring    []*entry
	hand    int
	cap     int
	// installs counts the pages committed to this shard, so that a reader notices when what
	// it read from the file may since have been replaced.
	installs uint64
	hits     atomic.Uint64
	misses   atomic.Uint64
	evicts   atomic.Uint64
}

type Pool struct {
	file      *storage.File
	shards    [numShards]shard
	versioned atomic.Int64 // number of entries currently retaining prev versions
}

type Stats struct {
	Hits, Misses, Evictions uint64
	Cached, Dirty           int
}

func New(file *storage.File, capacity int) *Pool {
	capacity = max(capacity, 1)
	p := &Pool{file: file}
	base := capacity / numShards
	rem := capacity % numShards
	for i := range numShards {
		c := base
		if i < rem {
			c++
		}
		if c == 0 {
			c = 1
		}
		p.shards[i] = shard{
			entries: make(map[page.ID]*entry, c),
			ring:    make([]*entry, 0, c),
			cap:     c,
		}
	}
	return p
}

func (b *Pool) shardFor(id page.ID) *shard {
	// Spread sequential page IDs evenly across shards.
	return &b.shards[uint64(id)&(numShards-1)]
}

// Get returns the latest committed version of id. Callers must not modify it.
func (b *Pool) Get(id page.ID) (page.Page, error) {
	return b.GetAt(id, ^uint64(0))
}

// GetAt returns the newest committed version of id visible at snapTx
// (i.e. with txID <= snapTx). Callers must not modify the returned page.
func (b *Pool) GetAt(id page.ID, snapTx uint64) (page.Page, error) {
	s := b.shardFor(id)
	for try := 0; ; try++ {
		p, again, err := b.getAt(s, id, snapTx, try >= maxTries)
		if !again {
			return p, err
		}
	}
}

// maxTries is how often a page is read without holding up others.
const maxTries = 3

// getAt is one attempt of GetAt. It asks for another if the page may have been replaced
// while it was read, which cannot happen if the shard is locked meanwhile.
func (b *Pool) getAt(s *shard, id page.ID, snapTx uint64, locked bool) (_ page.Page, again bool, _ error) {
	// Fast path: shared lock only, zero allocations, atomic reference bit.
	s.mu.RLock()
	if e, ok := s.entries[id]; ok {
		if !e.ref.Load() {
			e.ref.Store(true)
		}
		p := resolveVersion(e, snapTx)
		s.mu.RUnlock()
		s.hits.Add(1)
		return visible(p, id, snapTx)
	}
	installs := s.installs
	s.mu.RUnlock()

	s.misses.Add(1)
	var p page.Page
	var err error
	if locked {
		s.mu.Lock()
		installs = s.installs
	} else {
		p, err = b.file.Read(id) // outside the lock so disk misses run in parallel
		s.mu.Lock()
	}
	if e, ok := s.entries[id]; ok {
		// Another reader or a concurrent commit installed this page first.
		e.ref.Store(true)
		got := resolveVersion(e, snapTx)
		s.mu.Unlock()
		return visible(got, id, snapTx)
	}
	if installs != s.installs {
		// It may have been committed, and have left the cache for the file, since it was
		// read. Then p is out of date, or was read while being written.
		s.mu.Unlock()
		return nil, true, nil
	}
	if locked {
		p, err = b.file.Read(id)
	}
	if err != nil {
		s.mu.Unlock()
		return nil, false, err
	}
	e := &entry{id: id, txID: 0, p: p}
	e.ref.Store(true)
	s.entries[id] = e
	s.ring = append(s.ring, e)
	err = b.evictShard(s)
	s.mu.Unlock()
	return p, false, err
}

// visible reports a version that is gone as an error, as any other would be wrong.
func visible(p page.Page, id page.ID, snapTx uint64) (page.Page, bool, error) {
	if p == nil {
		return nil, false, fmt.Errorf("page %d is no longer kept as of transaction %d", id, snapTx)
	}
	return p, false, nil
}

func resolveVersion(e *entry, snapTx uint64) page.Page {
	if e.txID <= snapTx {
		return e.p
	}
	for v := e.prev; v != nil; v = v.prev {
		if v.txID <= snapTx {
			return v.p
		}
	}
	return nil
}

// Install publishes a new sealed version of a page without retaining older
// snapshot versions. The log record for it must already be durable.
func (b *Pool) Install(p page.Page) error {
	return b.InstallAt(nil, p, 0, ^uint64(0))
}

// InstallAt publishes a new sealed version of p at txID. If oldestReader < txID,
// the superseded version (either the currently cached one or base) is retained
// in memory so active snapshot readers at >= oldestReader continue to see a
// consistent view without blocking this commit.
func (b *Pool) InstallAt(base, p page.Page, txID, oldestReader uint64) error {
	s := b.shardFor(p.ID())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.installs++

	if e, ok := s.entries[p.ID()]; ok {
		hadPrev := e.hasPrev
		if oldestReader < txID {
			e.prev = &version{txID: e.txID, p: e.p, prev: e.prev}
			e.hasPrev = true
		} else {
			e.prev = nil
			e.hasPrev = false
		}
		e.p = p
		e.txID = txID
		if e.hasPrev {
			pruneChain(e, oldestReader)
		}
		if !hadPrev && e.hasPrev {
			b.versioned.Add(1)
		} else if hadPrev && !e.hasPrev {
			b.versioned.Add(-1)
		}
		e.dirty = true
		e.ref.Store(true)
		return nil
	}

	e := &entry{id: p.ID(), txID: txID, p: p, dirty: true}
	e.ref.Store(true)
	if base != nil && oldestReader < txID {
		e.prev = &version{txID: 0, p: base}
		e.hasPrev = true
		b.versioned.Add(1)
	}
	s.entries[p.ID()] = e
	s.ring = append(s.ring, e)
	return b.evictShard(s)
}

// HasVersions reports whether any cached page currently retains older snapshot
// versions. It is a single atomic load.
func (b *Pool) HasVersions() bool { return b.versioned.Load() > 0 }

// PrunePages drops historical versions for a specific set of pages that are no
// longer visible to any reader at or above oldestReader.
func (b *Pool) PrunePages(ids []page.ID, oldestReader uint64) error {
	if b.versioned.Load() == 0 {
		return nil
	}
	var firstErr error
	for _, id := range ids {
		s := b.shardFor(id)
		s.mu.Lock()
		if e, ok := s.entries[id]; ok && e.hasPrev {
			if pruneChain(e, oldestReader) {
				if !e.hasPrev {
					b.versioned.Add(-1)
				}
				if len(s.ring) > s.cap {
					if err := b.evictShard(s); err != nil && firstErr == nil {
						firstErr = err
					}
				}
			}
		}
		s.mu.Unlock()
	}
	return firstErr
}

// Prune drops historical page versions that are no longer visible to any reader
// at or above oldestReader, and evicts any excess pages that were pinned solely
// for those snapshots.
func (b *Pool) Prune(oldestReader uint64) error {
	if b.versioned.Load() == 0 {
		return nil
	}
	var firstErr error
	for i := range numShards {
		s := &b.shards[i]
		s.mu.Lock()
		pruned := false
		for _, e := range s.ring {
			if e.hasPrev {
				if pruneChain(e, oldestReader) {
					if !e.hasPrev {
						b.versioned.Add(-1)
					}
					pruned = true
				}
			}
		}
		if pruned && len(s.ring) > s.cap {
			if err := b.evictShard(s); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		s.mu.Unlock()
	}
	return firstErr
}

// pruneChain trims versions strictly older than the newest version visible to
// oldestReader. Reports true if any version was dropped.
func pruneChain(e *entry, oldestReader uint64) bool {
	if !e.hasPrev {
		return false
	}
	if e.txID <= oldestReader {
		e.prev = nil
		e.hasPrev = false
		return true
	}
	cur := e.prev
	for cur != nil {
		if cur.txID <= oldestReader {
			if cur.prev != nil {
				cur.prev = nil
				return true
			}
			return false
		}
		cur = cur.prev
	}
	return false
}

// evictShard runs Clock eviction on s until len(s.ring) <= s.cap or all
// remaining entries are pinned by active snapshot readers. Must hold s.mu.Lock.
func (b *Pool) evictShard(s *shard) error {
	for len(s.ring) > s.cap {
		n := len(s.ring)
		evicted := false
		// Up to 2 full sweeps: first clears ref bits, second evicts unreferenced.
		for scanned := 0; scanned < 2*n; scanned++ {
			if s.hand >= len(s.ring) {
				s.hand = 0
			}
			e := s.ring[s.hand]
			if e.hasPrev {
				// Pinned in memory until older snapshot readers finish.
				s.hand++
				continue
			}
			if e.ref.Swap(false) {
				s.hand++
				continue
			}
			if e.dirty {
				if err := b.file.Write(e.p); err != nil {
					return err
				}
			}
			delete(s.entries, e.id)
			last := len(s.ring) - 1
			s.ring[s.hand] = s.ring[last]
			s.ring[last] = nil
			s.ring = s.ring[:last]
			if s.hand >= len(s.ring) {
				s.hand = 0
			}
			s.evicts.Add(1)
			evicted = true
			break
		}
		if !evicted {
			// All entries in this shard currently hold active snapshot chains;
			// allow temporary overshoot until Prune runs.
			return nil
		}
	}
	return nil
}

// Flush writes every dirty latest page and syncs the data file, which also
// covers pages written earlier by eviction.
func (b *Pool) Flush() error {
	type dirtyPage struct {
		s *shard
		e *entry
		p page.Page
	}
	var dirty []dirtyPage
	for i := range numShards {
		s := &b.shards[i]
		s.mu.Lock()
		for _, e := range s.ring {
			if e.dirty {
				dirty = append(dirty, dirtyPage{s: s, e: e, p: e.p})
			}
		}
		s.mu.Unlock()
	}
	sort.Slice(dirty, func(i, j int) bool { return dirty[i].p.ID() < dirty[j].p.ID() })
	for _, d := range dirty {
		if err := b.file.Write(d.p); err != nil {
			return err
		}
	}
	if err := b.file.Sync(); err != nil {
		return err
	}
	for _, d := range dirty {
		d.s.mu.Lock()
		// Clear dirty only if a newer commit hasn't replaced d.p since we snapped it.
		if d.e.p != nil && &d.e.p[0] == &d.p[0] {
			d.e.dirty = false
		}
		d.s.mu.Unlock()
	}
	return nil
}

func (b *Pool) Stats() Stats {
	var st Stats
	for i := range numShards {
		s := &b.shards[i]
		s.mu.RLock()
		st.Hits += s.hits.Load()
		st.Misses += s.misses.Load()
		st.Evictions += s.evicts.Load()
		st.Cached += len(s.ring)
		for _, e := range s.ring {
			if e.dirty {
				st.Dirty++
			}
		}
		s.mu.RUnlock()
	}
	return st
}
