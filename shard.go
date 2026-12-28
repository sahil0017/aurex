package aurex

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/cognitive"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// Tenants can be on several databases, called shards, each with its own server or cluster.
// One database has the list: which shards there are, and which tenant is on which. Whoever
// comes to it for a tenant that is elsewhere is passed on by its server. A shard needs to know
// only that it holds tenants for another database, and which.
//
// A tenant is made on its shard first and then put on the list, and removed in the same
// order, so what is on the list exists. An interruption can leave one that is not on the
// list. Making it again finds it.

// HostCall is what one database asks of another that holds tenants for it.
type HostCall struct {
	Do     string // "check", "create", "drop" or "limit"
	For    string // the fingerprint of the database that asks
	Tenant string
	ID     string
	Limits agent.Limits
}

// Reach is how a database asks another at an address. It returns the id of the tenant.
type Reach func(ctx context.Context, address string, c HostCall) (id string, err error)

// Reach sets how other databases are reached. Package server/local does this.
func (db *DB) Reach(fn Reach) { db.reach.Store(&fn) }

// Elsewhere is the error for a tenant that is on another shard.
type Elsewhere struct {
	Tenant, Shard string
	Address       string // holds a secret
}

func (e *Elsewhere) Error() string {
	return fmt.Sprintf("tenant %s is on shard %s; use its token's own address, or aurex-cli with -tenant %[1]s", aql.Name(e.Tenant), aql.Name(e.Shard))
}

// elsewhere returns an *Elsewhere for a tenant that is on another shard.
func elsewhere(tx *engine.Tx, t agent.Tenant) error {
	if t.Shard == "" {
		return nil
	}
	s, err := agent.GetShard(tx, t.Shard)
	if err != nil {
		return err
	}
	return &Elsewhere{t.Name, t.Shard, s.Address}
}

// ask asks a shard for something.
func (db *DB) ask(ctx context.Context, address string, c HostCall) (string, error) {
	fn := db.reach.Load()
	if fn == nil {
		return "", errors.New("this program cannot reach other shards; a server can")
	}
	var err error
	if _, c.For, err = db.Identity(); err != nil {
		return "", err
	}
	return (*fn)(ctx, address, c)
}

// shards runs the statements that involve another shard. It returns nil for all others.
// Nothing here waits for another server during a transaction.
func (s *Session) shards(ctx context.Context, st aql.Statement) (*Result, error) {
	var ask HostCall
	var shard, tenant string
	switch st := st.(type) {
	case aql.AddShard:
		ask.Do = "check"
	case aql.CreateTenant:
		if st.Shard == "" {
			return nil, nil
		}
		shard, ask = st.Shard, HostCall{Do: "create", Tenant: st.Name, ID: agent.NewTenantID()}
	case aql.DropTenant:
		tenant, ask.Do = st.Name, "drop"
	case aql.LimitTenant:
		tenant, ask.Do, ask.Limits = st.Tenant, "limit", agent.Limits{Statements: st.Statements, Seconds: st.Seconds, Space: st.Space}
	default:
		return nil, nil
	}
	if err := s.ownsTenants(); err != nil {
		if tenant != "" { // as for any tenant
			return nil, nil
		}
		return nil, err
	}
	if a := s.rules(); a.Restricted {
		if err := s.permit(a, st); err != nil {
			return nil, err
		}
	}
	var at agent.Shard
	err := s.db.eng.View(func(tx *engine.Tx) (err error) {
		if tenant != "" {
			t, err := agent.GetTenant(tx, tenant)
			if err != nil || t.Shard == "" {
				return err
			}
			shard, ask.Tenant, ask.ID = t.Shard, t.Name, t.ID
		}
		if shard == "" {
			return nil
		}
		if ask.Do == "create" {
			if _, err := agent.GetTenant(tx, ask.Tenant); err == nil {
				return fmt.Errorf("tenant %s already exists", aql.Name(ask.Tenant))
			}
		}
		at, err = agent.GetShard(tx, shard)
		return err
	})
	if err != nil {
		return nil, err
	}
	if tenant != "" && shard == "" {
		return nil, nil // it is here
	}
	if s.tx != nil {
		return nil, errors.New("this involves another shard, so it cannot be used inside BEGIN")
	}
	if s.db.follows() {
		return nil, engine.ErrFollows
	}
	now := s.db.now()
	add, adding := st.(aql.AddShard)
	if adding {
		if _, err := url.Parse(strings.ReplaceAll(add.Address, ",", "")); err != nil || !strings.HasPrefix(add.Address, "aurex://host:") {
			return nil, errors.New("a shard's address is made there with CREATE TOKEN TO HOST TENANTS") // it must not show the token
		}
		at = agent.Shard{Name: add.Name, Address: add.Address, At: now.UTC()}
	}
	id, err := s.db.ask(ctx, at.Address, ask)
	if err != nil {
		return nil, fmt.Errorf("shard %s: %w", aql.Name(at.Name), err)
	}
	var r *Result
	err = s.db.eng.Update(func(tx *engine.Tx) error {
		switch st := st.(type) {
		case aql.AddShard:
			r = say("added shard %s; CREATE TENANT name ON %[1]s puts a tenant there", aql.Name(st.Name))
			return agent.PutShard(tx, at)
		case aql.CreateTenant:
			r = say("created tenant %s on shard %s", aql.Name(st.Name), aql.Name(shard))
			if id != ask.ID {
				r.note("the shard had this tenant already, with what is in it, from an earlier attempt or before a backup was restored")
			}
			r.note("to work in it, use -tenant %s", aql.Name(st.Name))
			if _, err := agent.GetShard(tx, shard); err != nil { // dropped meanwhile
				return err
			}
			_, err := agent.CreateTenant(tx, agent.Tenant{Name: st.Name, ID: id, Shard: shard}, now)
			return err
		case aql.DropTenant:
			r = say("dropped tenant %s and everything in it", aql.Name(st.Name))
			return agent.ForgetTenant(tx, st.Name, ask.ID)
		case aql.LimitTenant:
			l, err := agent.LimitTenant(tx, st)
			r = limitsOf(st.Tenant, l)
			return err
		}
		return nil
	})
	if err != nil && !saved(err) {
		return nil, err
	}
	s.relimit = true
	return r, errors.Join(err, s.applyLimits())
}

func limitsOf(tenant string, l agent.Limits) *Result {
	if l == (agent.Limits{}) {
		return say("tenant %s has no limits", aql.Name(tenant))
	}
	return say("tenant %s is limited to %s", aql.Name(tenant), l)
}

func (s *Session) inspectShards(tx *engine.Tx) (*Result, error) {
	if err := s.ownsTenants(); err != nil {
		return nil, err
	}
	all, err := agent.Shards(tx)
	if err != nil {
		return nil, err
	}
	ts, err := agent.Tenants(tx)
	if err != nil {
		return nil, err
	}
	n := map[string]int{}
	for _, t := range ts {
		n[t.Shard]++
	}
	r := &Result{Columns: []string{"shard", "servers", "added", "tenants"}, Message: plural(len(all), "shard")}
	for _, x := range all {
		_, servers, _ := strings.Cut(x.Address, "@") // without the token
		servers, _, _ = strings.Cut(servers, "?")
		r.row(x.Name, servers, x.At.Format(time.RFC3339), n[x.Name])
	}
	return r, nil
}

// Hosted does what another database asks about the tenants that this one holds for it. The
// token must be from CREATE TOKEN TO HOST TENANTS. Asking twice does no harm.
func (db *DB) Hosted(token string, c HostCall) (id string, err error) {
	if db.of != nil {
		return "", agent.ErrLogin
	}
	defer db.reading()()
	if err := db.eng.View(func(tx *engine.Tx) error { return agent.MayHost(tx, token) }); err != nil {
		return "", err
	}
	if _, me, err := db.Identity(); err != nil {
		return "", err
	} else if me == c.For {
		return "", errors.New("this is the same database")
	}
	if db.follows() {
		return "", engine.ErrFollows
	}
	if c.Do == "check" {
		return "", nil
	}
	if c.For == "" || c.Tenant == "" || !agent.IsTenantID(c.ID) {
		return "", errors.New("invalid request")
	}
	now := db.now()
	err = db.eng.Update(func(tx *engine.Tx) error {
		ts, err := agent.Tenants(tx)
		if err != nil {
			return err
		}
		var t agent.Tenant // which the call is about, if it is here
		for _, x := range ts {
			if x.ID == c.ID {
				t = x
				break
			}
			if x.Name == c.Tenant && x.For == c.For && c.Do == "create" {
				t = x
			}
		}
		id = t.ID
		if t.ID != "" && t.For != c.For {
			return errors.New("the tenant there belongs to another database")
		}
		switch c.Do {
		case "create":
			if t.ID != "" {
				if t.Name != c.Tenant {
					return errors.New("invalid request")
				}
				return nil
			}
			id = c.ID
			return makeTenant(tx, agent.Tenant{Name: c.Tenant, ID: c.ID, For: c.For}, now)
		case "drop":
			if t.ID == "" {
				return nil
			}
			return agent.DropTenant(tx, t.Name)
		case "limit":
			if t.ID == "" {
				return fmt.Errorf("tenant %s does not exist", aql.Name(c.Tenant))
			}
			_, err := agent.LimitTenant(tx, aql.LimitTenant{Tenant: t.Name, Statements: c.Limits.Statements, Seconds: c.Limits.Seconds, Space: c.Limits.Space})
			return err
		}
		return errors.New("invalid request")
	})
	if err != nil {
		return "", err
	}
	return id, db.loadLimits()
}

// HostedSession starts a session within a tenant that this database holds for another, whose
// server logs in with the token on behalf of its owner. The servers are where that one finds
// this, for the addresses that CREATE TOKEN gives.
func (db *DB) HostedSession(token, tenant, name string, locked bool, servers string) (*Session, error) {
	if db.of != nil {
		return nil, agent.ErrLogin
	}
	defer db.reading()()
	if err := db.eng.View(func(tx *engine.Tx) error { return agent.MayHost(tx, token) }); err != nil {
		return nil, err
	}
	t, err := db.Tenant(tenant)
	if err != nil {
		return nil, err
	}
	if t.of.now.Load().For == "" {
		return nil, fmt.Errorf("tenant %s does not exist", aql.Name(tenant)) // the shard's own are not its business
	}
	s := &Session{db: t, locked: locked, host: token, servers: servers, st: state{branch: cognitive.Main, epochs: map[string]uint64{}}}
	err = t.eng.View(func(tx *engine.Tx) (err error) { s.st.agent, err = agent.Get(tx, name); return err })
	if err != nil {
		return nil, err
	}
	return s, nil
}
