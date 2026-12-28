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

	loading sync.Mutex                             // held while putting into effect what was committed
	rules   atomic.Pointer[map[string]agent.Agent] // of agents held back in some way, as last committed
	limiter limiter
	meaning *meaning
	numbers *kv.Counter
	advice  advice
	copies  copies
	hosts   []string
	reach   atomic.Pointer[Reach]
	copy    *copyState // or nil if this does not follow another database

	tenants tenants
	of      *tenancy // or nil if this is not a tenant
	closing atomic.Bool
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
	if db.now == nil {
		db.now = time.Now
	}
	if o.Engine.Term > 0 {
		err = e.Stamp()
	}
	if err == nil {
		err = e.Update(func(tx *engine.Tx) error { return initialise(tx, db.now()) })
	}
	if err == nil {
		err = db.start()
	}
	if err != nil {
		return nil, errors.Join(err, e.Close())
	}
	return db, nil
}

// initialise makes what every database has, and every tenant, if it is missing.
func initialise(tx *engine.Tx, now time.Time) error {
	if err := kv.Init(tx); err != nil {
		return err
	}
	if err := cognitive.Init(tx, now); err != nil {
		return err
	}
	return agent.Init(tx, now)
}

// start gets a database that has been initialised ready for sessions.
func (db *DB) start() error {
	db.writes = newGroup(db.eng, db.numbers)
	db.writes.last = db.countUsed
	if err := db.eng.View(db.numbers.Start); err != nil {
		return err
	}
	if err := db.loadLimits(); err != nil {
		return err
	}
	db.meaning = newMeaning(db)
	err := db.meaning.load()
	if err != nil {
		db.meaning.close()
	}
	return err
}

// Warm starts reading embeddings into memory and returns at once, so that the first search
// by meaning need not wait for all of them, and groups them for APPROXIMATE if there are
// enough. Use it in a program that stays open. It reads no more than
// Options.EmbeddingMemory, and not those of tenants. Close stops it.
func (db *DB) Warm() {
	go db.eng.View(func(tx *engine.Tx) error { // if this fails, so will the search, which says why
		return db.router.Load(tx, db.closing.Load)
	})
}

// Close waits for transactions, so close sessions first. A tenant closes with the database
// it is in, so closing it by itself does nothing.
func (db *DB) Close() error {
	if db.of != nil {
		return nil
	}
	db.closing.Store(true)
	db.closeTenants()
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
	host    string // the token, if it is for the owner of a database that has this tenant here
	servers string // if set, where clients find the server
	relimit bool   // limits were changed and not yet put into effect

	from *outside // if it came to a tenant with USE TENANT
}

// Session starts a session as a registered agent, on the main branch. If locked,
// it can never act as another agent; use that for sessions driven by a model.
func (db *DB) Session(name string, locked bool) (*Session, error) {
	defer db.reading()()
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
	defer s.db.reading()()
	if err := s.db.dropped(); err != nil {
		s.rollback()
		if s.from != nil {
			s.db, s.st, s.from = s.from.db, s.from.st, nil
			err = fmt.Errorf("%w; this session is now outside any tenant, and ran nothing", err)
		}
		return nil, err
	}
	if s.token != "" { // it may have been revoked
		if err := s.db.eng.View(func(tx *engine.Tx) error { _, err := agent.Login(tx, s.token); return err }); err != nil {
			s.rollback()
			return nil, err
		}
	}
	if s.host != "" {
		if err := s.db.of.root.eng.View(func(tx *engine.Tx) error { return agent.MayHost(tx, s.host) }); err != nil {
			s.rollback()
			return nil, err
		}
	}
	var out []*Result
	for i, st := range stmts {
		var r *Result
		err := stopped(ctx)
		if err == nil {
			err = s.limited(st)
		}
		if err == nil {
			r, err = s.exec(ctx, st)
		}
		if s.fuller(err) {
			var full []aql.Statement
			if full, err = aql.ParseFull(text, values); err == nil {
				r, err = s.exec(ctx, full[i])
			}
		}
		if err != nil {
			if s.tx != nil {
				s.rollback()
				err = fmt.Errorf("%w\nthe transaction was rolled back", err)
			}
			if saved(err) && r != nil {
				out = append(out, r)
			}
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// saved reports whether an error came after the changes had been saved. They stay, so what
// goes with them must too, and the result is given along with the error.
func saved(err error) bool { return errors.Is(err, engine.ErrUnconfirmed) }

func stopped(ctx context.Context) error {
	if ctx.Err() != nil {
		return engine.ErrStopped
	}
	return nil
}

func (s *Session) exec(ctx context.Context, st aql.Statement) (r *Result, err error) {
	switch st := st.(type) {
	case aql.Begin:
		if s.db.follows() {
			return nil, engine.ErrFollows
		}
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
			err := s.commitConcurrent()
			if err != nil && !saved(err) {
				return nil, err
			}
			s.db.meaning.nudge()
			return say("committed"), errors.Join(err, s.applyLimits())
		}
		tx := s.tx
		s.tx = nil
		err := s.db.countUsed(tx)
		if err == nil {
			err = tx.Commit()
		}
		if err != nil && !saved(err) {
			tx.Rollback()
			s.st = s.saved
			return nil, err
		}
		s.db.meaning.nudge()
		return say("committed"), errors.Join(err, s.applyLimits())
	case aql.Rollback:
		if s.tx == nil {
			return nil, errors.New("not in a transaction")
		}
		s.rollback()
		return say("rolled back"), nil
	case aql.Help:
		return say("%s", aql.Summary), nil
	case aql.UseTenant:
		return s.useTenant(st)
	}
	if r, err := s.shards(ctx, st); r != nil || err != nil {
		return r, err
	}
	if st, err = s.askModel(ctx, st); err != nil {
		return nil, err
	}
	now := s.db.now()
	run := func(tx *engine.Tx) (err error) {
		ctx, cancel, explain := s.timed(ctx)
		defer cancel()
		// Others may share the transaction, and saving it must not be stopped.
		tx.Stop, tx.Wasted = ctx.Done(), s.db.advice.note
		defer func() { tx.Stop, tx.Wasted = nil, nil }()
		if r, err = s.do(tx, st, now); err == nil {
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
	if err != nil && !saved(err) {
		s.st, s.relimit = before, false
		return nil, err
	}
	if _, ok := st.(aql.EmbedWith); ok {
		return r, errors.Join(err, s.db.meaning.load())
	}
	s.db.meaning.nudge()
	return r, errors.Join(err, s.applyLimits())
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
	within := func(q *aql.Query) error { // the claims that a query finds by meaning
		return aql.EachSource(q, func(f *aql.Source) error {
			r, ok := f.Finds.(aql.Recall)
			if ok && r.NearText != "" {
				err := near(&r)
				f.Finds = r
				return err
			}
			return nil
		})
	}
	switch x := st.(type) {
	case aql.Query:
		return x, within(&x)
	case aql.InsertQuery:
		return x, within(x.Query)
	case aql.Recall:
		err = near(&x)
		return x, err
	case aql.Explain:
		if q, ok := x.Statement.(aql.Recall); ok {
			err = near(&q)
			x.Statement = q
		} else if q, ok := x.Statement.(aql.Query); ok {
			err = within(&q)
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
