package aurex

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// ErrConflict means that COMMIT saved nothing, because of what others saved since BEGIN
// CONCURRENT. Running the whole transaction again is the way on.
var ErrConflict = errors.New("others changed what this transaction depends on, so nothing was saved; run it again from BEGIN CONCURRENT")

// attempt is a transaction started with BEGIN CONCURRENT. It works on its own copy of the
// database as it was, so it neither waits nor makes others wait. To commit, its
// statements are run again on the database as it is. If every one gives the result it
// gave before, the transaction might as well have run at that moment, all at once, and is
// saved. Otherwise it is not.
type attempt struct {
	numbers *kv.Numbers
	steps   []step
	writes  bool
}

type step struct {
	st     aql.Statement
	now    time.Time
	result [sha256.Size]byte
}

func digest(r *Result) ([sha256.Size]byte, error) {
	b, err := json.Marshal(r)
	return sha256.Sum256(b), err
}

// telling reports whether a statement only describes AUREX itself, in a way that others
// change all the time and that nothing should be decided by.
func telling(st aql.Statement) bool {
	switch st := st.(type) {
	case aql.Explain:
		return true
	case aql.Inspect:
		return st.What == "ROUTER" || st.What == "MODEL" || st.What == "DATABASE" || st.What == "ADVICE" || st.What == "COPIES"
	}
	return false
}

// joinable returns an error for statements whose results cannot be repeated.
func joinable(st aql.Statement) error {
	if _, ok := st.(aql.CreateToken); ok {
		return errors.New("CREATE TOKEN gives a different token each time, so it cannot be used inside BEGIN CONCURRENT")
	}
	return nil
}

func (a *attempt) did(st aql.Statement, now time.Time, r *Result) error {
	if telling(st) {
		return nil
	}
	d, err := digest(r)
	a.steps = append(a.steps, step{st, now, d})
	a.writes = a.writes || !readOnly(st)
	return err
}

func (s *Session) beginConcurrent() (*Result, error) {
	tx, err := s.db.eng.Sketch()
	if err != nil {
		return nil, err
	}
	s.tx, s.saved, s.began = tx, s.snapshot(), time.Now()
	s.attempt = &attempt{numbers: s.db.numbers.Serve(tx, true)}
	return say("transaction started; others can write meanwhile, so COMMIT may ask to run it again"), nil
}

func (s *Session) commitConcurrent() error {
	a := s.attempt
	s.tx.Rollback()
	s.tx, s.attempt = nil, nil
	if !a.writes {
		return nil // it saw one moment, which is all that reading needs
	}
	err := s.db.writes.update(func(tx *engine.Tx) error {
		s.st = s.saved.clone()
		if n, ok := tx.Numbers.(*kv.Numbers); ok {
			names := n.Names
			n.Names, n.Given = nil, a.numbers.Names
			defer func() { n.Names, n.Given = names, nil }()
		}
		for _, x := range a.steps {
			r, err := s.do(tx, x.st, x.now)
			if err != nil {
				return fmt.Errorf("%w (%v)", ErrConflict, err)
			}
			if d, err := digest(r); err != nil {
				return err
			} else if d != x.result {
				return ErrConflict
			}
		}
		return nil
	})
	if err != nil && !saved(err) {
		s.st, s.relimit = s.saved, false
	}
	return err
}
