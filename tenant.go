package aurex

import (
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/cognitive"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

// A tenant is a DB of its own, on a space of the same engine. Nothing in a tenant's DB can
// name what is outside its space, so statements need not check. It shares the files, the
// log, memory for pages and embeddings, and the turn to write.

// tenancy is what makes a DB a tenant.
type tenancy struct {
	root    *DB
	now     atomic.Pointer[agent.Tenant] // as last committed
	dropped atomic.Bool
}

// tenants are those of a database that have been used since it was opened. The database's
// loading lock protects them.
type tenants struct {
	open map[string]*DB // by id
	gone []*DB          // dropped, and perhaps still finishing something
}

func (db *DB) id() string {
	if db.of == nil {
		return ""
	}
	return db.of.now.Load().ID
}

// Tenant returns a tenant made with CREATE TENANT, for sessions within it.
func (db *DB) Tenant(name string) (*DB, error) {
	t, err := db.tenantBy(func(t agent.Tenant) bool { return t.Name == name })
	if err == nil && t == nil {
		err = fmt.Errorf("tenant %s does not exist", aql.Name(name))
	}
	return t, err
}

// tenantBy returns the tenant that is wanted, or nil.
func (db *DB) tenantBy(want func(agent.Tenant) bool) (*DB, error) {
	if db.of != nil {
		return nil, errOutside("a tenant has no tenants")
	}
	db.loading.Lock()
	defer db.loading.Unlock()
	var ts []agent.Tenant
	i := -1
	err := db.eng.View(func(tx *engine.Tx) (err error) {
		if ts, err = agent.Tenants(tx); err != nil {
			return err
		}
		if i = slices.IndexFunc(ts, want); i < 0 {
			return nil
		}
		return elsewhere(tx, ts[i])
	})
	if err != nil {
		return nil, err
	}
	if i < 0 {
		return nil, nil
	}
	if t := db.tenants.open[ts[i].ID]; t != nil {
		return t, nil
	}
	t := &DB{eng: db.eng.Space(ts[i].ID), numbers: new(kv.Counter), router: db.router.Another(), now: db.now, of: &tenancy{root: db}}
	t.of.now.Store(&ts[i])
	// It was initialised when it was created, but perhaps by a version that had less.
	var ready bool
	err = t.eng.View(func(tx *engine.Tx) (err error) { ready, err = kv.Ready(tx); return err })
	if err == nil && !ready {
		err = t.eng.Update(func(tx *engine.Tx) error {
			if err := initialise(tx, t.now()); err != nil {
				return err
			}
			return t.countUsed(tx)
		})
	}
	if err == nil {
		err = t.start()
	}
	if err != nil {
		return nil, fmt.Errorf("tenant %s: %w", aql.Name(ts[i].Name), err)
	}
	if db.tenants.open == nil {
		db.tenants.open = map[string]*DB{}
	}
	db.tenants.open[ts[i].ID] = t
	return t, nil
}

// update puts into effect what was committed about tenants.
func (o *tenants) update(ts []agent.Tenant) {
	for id, t := range o.open {
		i := slices.IndexFunc(ts, func(t agent.Tenant) bool { return t.ID == id })
		if i >= 0 {
			t.of.now.Store(&ts[i])
			continue
		}
		t.of.dropped.Store(true)
		t.meaning.stop()
		t.router.Release()
		delete(o.open, id)
		o.gone = append(o.gone, t)
	}
}

func (db *DB) closeTenants() {
	db.loading.Lock()
	defer db.loading.Unlock()
	for _, t := range db.tenants.open {
		t.meaning.close()
	}
	for _, t := range db.tenants.gone {
		t.meaning.close()
	}
}

// dropped returns an error if this is a tenant that was dropped.
func (db *DB) dropped() error {
	if db.of != nil && db.of.dropped.Load() {
		return fmt.Errorf("tenant %s was dropped", aql.Name(db.of.now.Load().Name))
	}
	return nil
}

// countUsed is called at the end of each transaction in a tenant.
func (db *DB) countUsed(tx *engine.Tx) error {
	if db.of == nil {
		return nil
	}
	return agent.CountUsed(tx, 0)
}

// outside is where a session was before USE TENANT.
type outside struct {
	db *DB
	st state
}

func errOutside(why string) error {
	return errors.New(why + ", so do this outside any tenant")
}

// Tenant returns the name of the tenant a session is in, or "".
func (s *Session) Tenant() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db.of == nil {
		return ""
	}
	return s.db.of.now.Load().Name
}

func (s *Session) useTenant(st aql.UseTenant) (*Result, error) {
	if s.tx != nil {
		return nil, errors.New("USE TENANT cannot be used inside BEGIN")
	}
	if s.db.of != nil && s.from == nil {
		return nil, fmt.Errorf("this session belongs to tenant %s", aql.Name(s.db.of.now.Load().Name))
	}
	if s.from == nil {
		if err := s.notLocked("use tenants"); err != nil {
			return nil, err
		}
		if a := s.rules(); a.Restricted {
			if err := s.permit(a, st); err != nil {
				return nil, err
			}
		}
	}
	from := s.from
	if from == nil {
		from = &outside{s.db, s.st}
	}
	if st.Name == "" {
		s.db, s.st, s.from = from.db, from.st, nil
		return say("outside any tenant"), nil
	}
	t, err := from.db.Tenant(st.Name)
	if err != nil {
		return nil, err
	}
	next := state{branch: cognitive.Main, epochs: map[string]uint64{}}
	if err := t.eng.View(func(tx *engine.Tx) (err error) { next.agent, err = agent.Get(tx, agent.Default); return err }); err != nil {
		return nil, err
	}
	s.db, s.st, s.from = t, next, from
	return say("in tenant %s as %s", aql.Name(st.Name), aql.Name(agent.Default)), nil
}

func (s *Session) manageTenants(tx *engine.Tx, st aql.Statement, now time.Time) (*Result, error) {
	if err := s.ownsTenants(); err != nil {
		return nil, err
	}
	s.relimit = true
	switch st := st.(type) {
	case aql.CreateTenant:
		return say("created tenant %s; USE TENANT %[1]s to work in it", aql.Name(st.Name)),
			makeTenant(tx, agent.Tenant{Name: st.Name, ID: agent.NewTenantID()}, now)
	case aql.DropShard:
		return say("dropped shard %s", aql.Name(st.Name)), agent.DropShard(tx, st.Name)
	case aql.DropTenant:
		return say("dropped tenant %s and everything in it", aql.Name(st.Name)), agent.DropTenant(tx, st.Name)
	case aql.LimitTenant:
		l, err := agent.LimitTenant(tx, st)
		if err != nil {
			return nil, err
		}
		return limitsOf(st.Tenant, l), nil
	}
	return nil, fmt.Errorf("unhandled statement %T", st)
}

func makeTenant(tx *engine.Tx, t agent.Tenant, now time.Time) error {
	if _, err := agent.CreateTenant(tx, t, now); err != nil {
		return err
	}
	before, err := tx.Grown()
	if err != nil {
		return err
	}
	return tx.Within(t.ID, func() error {
		if err := initialise(tx, now); err != nil {
			return err
		}
		return agent.CountUsed(tx, before)
	})
}

func (s *Session) ownsTenants() error {
	if s.db.of != nil {
		return errOutside("a tenant has no tenants")
	}
	return s.notLocked("manage tenants")
}

func (s *Session) inspectTenants(tx *engine.Tx) (*Result, error) {
	if err := s.ownsTenants(); err != nil {
		return nil, err
	}
	ts, err := agent.Tenants(tx)
	if err != nil {
		return nil, err
	}
	r := &Result{Columns: []string{"tenant", "created", "limits", "MB used", "shard"}, Message: plural(len(ts), "tenant")}
	for _, t := range ts {
		if t.Shard != "" {
			r.row(t.Name, t.At.Format(time.RFC3339), t.Describe(), nil, t.Shard)
			continue
		}
		var used int64
		if err := tx.Within(t.ID, func() (err error) { used, err = agent.Used(tx); return err }); err != nil {
			return nil, err
		}
		r.row(t.Name, t.At.Format(time.RFC3339), t.Describe(), round(float64(used)/(1<<20)), "")
	}
	return r, nil
}

func checkTenants(tx *engine.Tx) error {
	ts, err := agent.Tenants(tx)
	for _, t := range ts {
		if err == nil && t.Shard == "" {
			if err = tx.Within(t.ID, func() error { return record.Check(tx) }); err != nil {
				err = fmt.Errorf("tenant %s: %w", aql.Name(t.Name), err)
			}
		}
	}
	return err
}
