package aurex

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/core/engine"
)

// copies are those that follow the database at present.
type copies struct {
	mu  sync.Mutex
	all []*follower
}

type follower struct {
	where       string
	since, last time.Time // when it connected, and when it last had everything up to tx
	tx          uint64
}

// MayCopy returns nil if a token was made with CREATE TOKEN TO COPY and is still valid.
func (db *DB) MayCopy(token string) error {
	return db.eng.View(func(tx *engine.Tx) error { return agent.MayCopy(tx, token) })
}

// Feed keeps a copy up to date over a connection until it ends, which the caller must see to
// before closing the database. An engine.Copy is at the other end. INSPECT COPIES says where
// the copy is. If allowed is not nil, it is asked before anything is sent, and an error ends it.
// Whoever gets this gets everything in the database.
func (db *DB) Feed(from io.Reader, to io.Writer, where string, allowed func() error) error {
	return db.FeedEvery(0, from, to, where, func(uint64) error {
		if allowed == nil {
			return nil
		}
		return allowed()
	})
}

// FeedEvery is Feed for a cluster: it also sends something when nothing has happened for a
// time. note is called with the transaction that the copy has confirmed, or 0.
func (db *DB) FeedEvery(quiet time.Duration, from io.Reader, to io.Writer, where string, note func(confirmed uint64) error) error {
	if db.of != nil {
		return errOutside("a copy has every tenant")
	}
	f := &follower{where: where, since: db.now()}
	db.copies.mu.Lock()
	db.copies.all = append(db.copies.all, f)
	db.copies.mu.Unlock()
	defer func() {
		db.copies.mu.Lock()
		defer db.copies.mu.Unlock()
		for i, x := range db.copies.all {
			if x == f {
				db.copies.all = append(db.copies.all[:i:i], db.copies.all[i+1:]...)
				return
			}
		}
	}()
	return db.eng.FeedEvery(quiet, from, to, func(confirmed uint64) error {
		if confirmed > 0 {
			db.copies.mu.Lock()
			f.tx, f.last = confirmed, db.now()
			db.copies.mu.Unlock()
		}
		return note(confirmed)
	})
}

// Resign makes all changes fail from now on, for a leader that has been replaced.
func (db *DB) Resign() { db.eng.Resign() }

// Position is how far the database is, to compare with copies of it.
func (db *DB) Position() (engine.Position, error) { return db.eng.Position() }

// Copies is how many follow, and have had everything at least once.
func (db *DB) Copies() int { return db.eng.Copies() }

// Failed returns an error if the database has stopped working.
func (db *DB) Failed() error { return db.eng.View(func(*engine.Tx) error { return nil }) }

// Hosts sets where the servers are, for the addresses that CREATE TOKEN gives.
func (db *DB) Hosts(hosts []string) { db.hosts = hosts }

// RequireCopies makes every change wait until n copies have saved it too, so that losing this
// database loses nothing that was answered as saved. With fewer connected, changes are
// refused with engine.ErrFewCopies. If they take longer than patience to confirm one, the
// answer is engine.ErrUnconfirmed, although it is saved here.
func (db *DB) RequireCopies(n int, patience time.Duration) { db.eng.RequireCopies(n, patience) }

func (s *Session) inspectCopies() (*Result, error) {
	if err := s.notLocked("see who copies the database"); err != nil {
		return nil, err
	}
	if s.db.of != nil {
		return nil, errOutside("a copy has every tenant")
	}
	if s.db.copy != nil {
		return s.db.copy.describe(), nil
	}
	now := s.db.eng.LastTx()
	c := &s.db.copies
	c.mu.Lock()
	defer c.mu.Unlock()
	r := &Result{Columns: []string{"copy", "connected", "state", "transactions behind", "last saved"}, Message: "1 copy"}
	if len(c.all) != 1 {
		r.Message = fmt.Sprintf("%d copies", len(c.all))
	}
	if n := s.db.eng.RequiredCopies(); n > 0 {
		r.note("each change waits until %d of them have saved it", n)
	}
	for _, f := range c.all {
		state, behind, last := "up to date", uint64(0), any(nil)
		switch {
		case f.tx == 0:
			state = "comparing"
		case f.tx < now:
			state, behind = "receiving", now-f.tx
		}
		if f.tx > 0 {
			last = f.last.Format(time.RFC3339)
		}
		r.row(f.where, f.since.Format(time.RFC3339), state, behind, last)
	}
	return r, nil
}

// Promote makes a copy that followed a database into one of its own. Nothing may be
// following into it. See engine.OpenCopy.
func Promote(dir string, o Options) error {
	if err := engine.Promote(dir, o.Engine); err != nil {
		return err
	}
	db, err := Open(dir, o) // so that any trouble shows now
	if err != nil {
		return err
	}
	return db.Close()
}
