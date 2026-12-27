// Package aurex is an embedded database for applications and AI agents. Open a
// database, start a session for an agent, and run AQL:
//
//	db, err := aurex.Open("mydb", aurex.Options{})
//	s, err := db.Session("user", false)
//	results, err := s.Exec(`REMEMBER acme.revenue = 20 SOURCE "annual report"`)
package aurex

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/cognitive"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

type Options struct {
	Engine engine.Options
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// EmbeddingMemory is the most memory, in bytes, for embeddings. Those that do
	// not fit are read from disk for each search. 0 means 256 MB; negative, none.
	EmbeddingMemory int
}

// DB is safe for concurrent use by many sessions.
type DB struct {
	eng    *engine.DB
	writes *group
	router *router.Router
	now    func() time.Time

	limits  atomic.Pointer[map[string]agent.Limits] // as last committed
	limiter limiter
	meaning *meaning
	numbers *kv.Counter
}

func Open(dir string, o Options) (*DB, error) {
	e, err := engine.Open(dir, o.Engine)
	if err != nil {
		return nil, err
	}
	if o.EmbeddingMemory == 0 {
		o.EmbeddingMemory = 256 << 20
	}
	db := &DB{eng: e, numbers: new(kv.Counter), router: router.New(o.EmbeddingMemory), now: o.Now}
	db.writes = newGroup(e, db.numbers)
	if db.now == nil {
		db.now = time.Now
	}
	err = e.Update(func(tx *engine.Tx) error {
		if err := kv.Init(tx); err != nil {
			return err
		}
		if err := cognitive.Init(tx, db.now()); err != nil {
			return err
		}
		if err := agent.Init(tx, db.now()); err != nil {
			return err
		}
		return db.numbers.Start(tx)
	})
	if err == nil {
		err = db.loadLimits()
	}
	if err != nil {
		return nil, errors.Join(err, e.Close())
	}
	db.meaning = newMeaning(db)
	if err := db.meaning.load(); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

// Close waits for transactions, so close sessions first.
func (db *DB) Close() error {
	db.meaning.close()
	return db.eng.Close()
}

// state is the part of a session that a rollback restores.
type state struct {
	agent  agent.Agent
	branch string
	epochs map[string]uint64 // tasks resumed here
}

// Session runs statements as one agent on one branch. It may be shared between
// goroutines, which then take turns. A session inside BEGIN blocks other
// sessions from writing until it ends.
type Session struct {
	db      *DB
	mu      sync.Mutex
	locked  bool
	st      state
	tx      *engine.Tx // between BEGIN and COMMIT
	saved   state      // as it was at BEGIN
	began   time.Time
	attempt *attempt // if it was BEGIN CONCURRENT

	token   string // if it logged in with one
	relimit bool   // limits were changed and not yet put into effect
}

// Session starts a session as a registered agent, on the main branch. If locked,
// it can never act as another agent; use that for sessions driven by a model.
func (db *DB) Session(name string, locked bool) (*Session, error) {
	s := &Session{db: db, locked: locked, st: state{branch: cognitive.Main, epochs: map[string]uint64{}}}
	err := db.eng.View(func(tx *engine.Tx) (err error) { s.st.agent, err = agent.Get(tx, name); return err })
	return s, err
}

// Agent and Branch describe where the session is, for prompts.
func (s *Session) Agent() string  { s.mu.Lock(); defer s.mu.Unlock(); return s.st.agent.Name }
func (s *Session) Branch() string { s.mu.Lock(); defer s.mu.Unlock(); return s.st.branch }

// InTransaction reports whether BEGIN is waiting for COMMIT.
func (s *Session) InTransaction() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.tx != nil }

// Blocking reports whether others that want to write wait for this session's transaction,
// which one started with BEGIN CONCURRENT does not make them do.
func (s *Session) Blocking() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tx != nil && s.attempt == nil
}

// Close rolls back any open transaction.
func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollback()
}

func (s *Session) rollback() {
	if s.tx != nil {
		s.tx.Rollback()
		s.tx, s.st, s.relimit, s.attempt = nil, s.saved, false, nil
	}
}

func (s *Session) snapshot() state { return s.st.clone() }

func (c state) clone() state {
	c.epochs = maps.Clone(c.epochs)
	return c
}

// Result is the outcome of one statement.
type Result struct {
	Message string   `json:"message,omitempty"`
	Columns []string `json:"columns,omitempty"`
	Rows    [][]any  `json:"rows,omitempty"`
	Notices []string `json:"notices,omitempty"`
}

func (r *Result) row(v ...any) { r.Rows = append(r.Rows, v) }

func (r *Result) note(format string, a ...any) {
	r.Notices = append(r.Notices, fmt.Sprintf(format, a...))
}

func say(format string, a ...any) *Result { return &Result{Message: fmt.Sprintf(format, a...)} }

// Exec runs statements in order, stopping at the first error and returning the
// results of those before it. Nothing runs if any statement has a syntax error.
// Each statement is its own transaction unless grouped with BEGIN and COMMIT; an
// error inside a group rolls the whole group back.
//
// args are values for the parameters $1, $2 and so on, or a single map[string]any for
// parameters with names. A value can stand wherever quoted text, a number, TRUE, FALSE,
// NULL or an embedding can, and is never read as AQL, so values from elsewhere are safe:
//
//	s.Exec(`FIND RECORDS IN customers WHERE name = $1`, name)
func (s *Session) Exec(text string, args ...any) ([]*Result, error) {
	return s.ExecContext(context.Background(), text, args...)
}

// ExecContext is Exec, except that cancelling ctx stops it with engine.ErrStopped. The
// statement being run then changes nothing. One that is already being saved, or is
// waiting for another session's transaction to end, first gets past that.
func (s *Session) ExecContext(ctx context.Context, text string, args ...any) ([]*Result, error) {
	values, err := aql.NewArgs(args...)
	if err != nil {
		return nil, err
	}
	stmts, err := aql.ParseWith(text, values)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" { // it may have been revoked
		if err := s.db.eng.View(func(tx *engine.Tx) error { _, err := agent.Login(tx, s.token); return err }); err != nil {
			s.rollback()
			return nil, err
		}
	}
	var out []*Result
	for _, st := range stmts {
		var r *Result
		err := stopped(ctx)
		if err == nil {
			err = s.limited(st)
		}
		if err == nil {
			r, err = s.exec(ctx, st)
		}
		if err != nil {
			if s.tx != nil {
				s.rollback()
				err = fmt.Errorf("%w\nthe transaction was rolled back", err)
			}
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

func stopped(ctx context.Context) error {
	if ctx.Err() != nil {
		return engine.ErrStopped
	}
	return nil
}

func (s *Session) exec(ctx context.Context, st aql.Statement) (r *Result, err error) {
	switch st := st.(type) {
	case aql.Begin:
		if s.tx != nil {
			return nil, errors.New("already in a transaction")
		}
		if st.Concurrent {
			return s.beginConcurrent()
		}
		tx, err := s.db.eng.Begin(true)
		if err != nil {
			return nil, err
		}
		s.db.numbers.Serve(tx, false)
		s.tx, s.saved, s.began = tx, s.snapshot(), time.Now()
		return say("transaction started"), nil
	case aql.Commit:
		if s.tx == nil {
			return nil, errors.New("not in a transaction")
		}
		if s.attempt != nil {
			if err := s.commitConcurrent(); err != nil {
				return nil, err
			}
			s.db.meaning.nudge()
			return say("committed"), s.applyLimits()
		}
		tx := s.tx
		s.tx = nil
		if err := tx.Commit(); err != nil {
			s.st = s.saved
			return nil, err
		}
		s.db.meaning.nudge()
		return say("committed"), s.applyLimits()
	case aql.Rollback:
		if s.tx == nil {
			return nil, errors.New("not in a transaction")
		}
		s.rollback()
		return say("rolled back"), nil
	case aql.Help:
		return say("%s", aql.Summary), nil
	}
	if st, err = s.askModel(ctx, st); err != nil {
		return nil, err
	}
	now := s.db.now()
	run := func(tx *engine.Tx) (err error) {
		ctx, cancel, explain := s.timed(ctx)
		defer cancel()
		// Others may share the transaction, and saving it must not be stopped.
		tx.Stop = ctx.Done()
		defer func() { tx.Stop = nil }()
		if r, err = s.run(tx, st, now); err == nil {
			err = stopped(ctx)
		}
		return explain(err)
	}
	if s.attempt != nil {
		if err = joinable(st); err == nil {
			err = run(s.tx)
		}
		if err == nil {
			err = s.attempt.did(st, now, r)
		}
		return r, err
	}
	if s.tx != nil {
		err = run(s.tx)
		return r, err
	}
	if readOnly(st) {
		err = s.db.eng.View(run)
		return r, err
	}
	before := s.snapshot()
	err = s.db.writes.update(func(tx *engine.Tx) error {
		s.st = before.clone() // an earlier attempt may have changed it
		return run(tx)
	})
	if err != nil {
		s.st, s.relimit = before, false
		return nil, err
	}
	if _, ok := st.(aql.EmbedWith); ok {
		return r, s.db.meaning.load()
	}
	s.db.meaning.nudge()
	return r, s.applyLimits()
}

// askModel does the part of a statement that needs the model, which must not hold up a
// transaction.
func (s *Session) askModel(ctx context.Context, st aql.Statement) (_ aql.Statement, err error) {
	ask := func(what string, fn func(ctx context.Context) error) error {
		if _, choosing := st.(aql.EmbedWith); s.tx != nil && (s.attempt == nil || choosing) {
			return fmt.Errorf("%s cannot be used inside BEGIN, since others would wait for the model", what)
		}
		ctx, cancel, explain := s.timed(ctx)
		defer cancel()
		return explain(fn(ctx))
	}
	near := func(q *aql.Recall) error {
		if q.NearText == "" {
			return nil
		}
		return ask("NEAR with text", func(ctx context.Context) error { return s.db.meaning.find(ctx, q) })
	}
	switch x := st.(type) {
	case aql.Recall:
		err = near(&x)
		return x, err
	case aql.Explain:
		if q, ok := x.Statement.(aql.Recall); ok {
			err = near(&q)
			x.Statement = q
		}
		return x, err
	case aql.EmbedWith:
		if err := s.notLocked("choose the model"); err != nil {
			return nil, err
		}
		err = ask("EMBED WITH", func(ctx context.Context) error { return s.db.meaning.choose(ctx, &x) })
		return x, err
	}
	return st, nil
}

// applyLimits puts committed limits into effect.
func (s *Session) applyLimits() error {
	if !s.relimit {
		return nil
	}
	s.relimit = false
	return s.db.loadLimits()
}
