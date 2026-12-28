package aurex

import (
	"errors"
	"io"
	"sync"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/internal/kv"
)

// Copy is a folder that follows a database elsewhere, and can be read meanwhile.
type Copy struct {
	eng *engine.Copy
	o   Options
	db  *DB // nil until there is something to read
}

// copyState is what a DB has if it is a copy.
type copyState struct {
	gate sync.RWMutex // held for writing while everything is replaced

	mu        sync.Mutex
	at        time.Time // the copy is as the database was then, by the database's clock
	connected bool
}

// OpenCopy opens a copy, or starts one in a folder that is empty or does not exist.
func OpenCopy(dir string, o Options) (*Copy, error) {
	e, err := engine.OpenCopy(dir, o.Engine)
	if err != nil {
		return nil, err
	}
	c := &Copy{eng: e, o: o}
	if err := c.show(); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	return c, nil
}

// Position is how far a copy in a cluster is. Do not call it while Follow runs.
func (c *Copy) Position() (engine.Position, error) { return c.eng.Position() }

// Confirming sets what is asked before a batch is confirmed. See engine.Copy.
func (c *Copy) Confirming(fn func(engine.Position) error) { c.eng.Confirming = fn }

// DB is for reading the copy. It is nil until the copy has been complete once. Closing it
// is left to the Copy. Do not call this while Follow runs, except from its note.
func (c *Copy) DB() *DB { return c.db }

// Close closes the copy, once Follow has ended and all sessions are closed.
func (c *Copy) Close() error {
	if c.db != nil {
		return c.db.Close()
	}
	return c.eng.Close()
}

// show makes the DB once there is something to read.
func (c *Copy) show() error {
	e := c.eng.DB()
	if e == nil || c.db != nil {
		return nil
	}
	if c.o.EmbeddingMemory == 0 {
		c.o.EmbeddingMemory = 256 << 20
	}
	db := &DB{eng: e, numbers: new(kv.Counter), router: router.New(c.o.EmbeddingMemory), now: c.o.Now, copy: &copyState{}}
	if db.now == nil {
		db.now = time.Now
	}
	if err := db.start(); err != nil {
		return err
	}
	c.eng.Gate, c.eng.Reset = replacing{db}, func() {
		db.router.Reset()
		for _, t := range db.tenants.open {
			t.router.Reset()
		}
	}
	c.db = db
	return nil
}

// Follow receives changes until the connection ends, which gives engine.ErrFeedLost and lets
// it be called again with another, or something else fails. It calls note after each batch.
func (c *Copy) Follow(from io.Reader, to io.Writer, note func(engine.Batch)) error {
	var failed error
	err := c.eng.Follow(until{from, &failed}, to, func(b engine.Batch) {
		if failed = c.show(); failed == nil {
			failed = c.db.refresh()
		}
		if failed != nil {
			return
		}
		s := c.db.copy
		s.mu.Lock()
		s.at, s.connected = b.At, true
		s.mu.Unlock()
		if note != nil {
			note(b)
		}
	})
	if c.db != nil {
		s := c.db.copy
		s.mu.Lock()
		s.connected = false
		s.mu.Unlock()
	}
	if failed != nil {
		return failed
	}
	return err
}

// until reads until there is an error.
type until struct {
	io.Reader
	err *error
}

func (u until) Read(b []byte) (int, error) {
	if *u.err != nil {
		return 0, *u.err
	}
	return u.Reader.Read(b)
}

// refresh puts into effect what has arrived about agents and tenants.
func (db *DB) refresh() error {
	err := db.loadLimits() // which also ends sessions of tenants that are gone
	db.loading.Lock()
	var open []*DB
	for _, t := range db.tenants.open {
		open = append(open, t)
	}
	db.loading.Unlock()
	for _, t := range open {
		err = errors.Join(err, t.loadLimits())
	}
	return err
}

func (db *DB) state() *copyState {
	if db.of != nil {
		return db.of.root.copy
	}
	return db.copy
}

// IsCopy reports whether this follows another database, and so can only be read.
func (db *DB) IsCopy() bool { return db.follows() }

func (db *DB) follows() bool { return db.state() != nil }

// reading keeps a copy from being replaced until the function it returns is called. It must
// not be used within itself.
func (db *DB) reading() func() {
	s := db.state()
	if s == nil {
		return func() {}
	}
	s.gate.RLock()
	return s.gate.RUnlock
}

// replacing is held while a copy is replaced: by then nobody reads, or opens a tenant.
type replacing struct{ db *DB }

func (r replacing) Lock()   { r.db.copy.gate.Lock(); r.db.loading.Lock() }
func (r replacing) Unlock() { r.db.loading.Unlock(); r.db.copy.gate.Unlock() }

func (s *copyState) describe() *Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := say("this is a copy that follows another database, and can only be read")
	r.Columns = []string{"state", "as of"}
	state, at := "not connected", any(nil)
	if s.connected {
		state = "following"
	}
	if !s.at.IsZero() {
		at = s.at.Format(time.RFC3339)
	}
	r.row(state, at)
	return r
}
