package aurex

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/cognitive"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

// DefaultPort is where AUREX listens on a network.
const DefaultPort = "7878"

// Login starts a session for whoever has a token made with CREATE TOKEN. It is locked to
// the token's agent, and ends when the token is revoked. The token says which tenant it is
// for, if any.
func (db *DB) Login(token string) (*Session, error) {
	if db.of == nil {
		defer db.reading()()
	}
	if id := agent.TokenTenant(token); id != "" && db.of == nil {
		t, err := db.tenantBy(func(t agent.Tenant) bool { return t.ID == id })
		if err == nil && t == nil {
			err = agent.ErrLogin
		}
		if err != nil {
			return nil, err
		}
		return t.Login(token)
	}
	s := &Session{db: db, locked: true, token: token, st: state{branch: cognitive.Main, epochs: map[string]uint64{}}}
	err := db.eng.View(func(tx *engine.Tx) (err error) { s.st.agent, err = agent.Login(tx, token); return err })
	if err != nil {
		return nil, err
	}
	return s, nil
}

// identity is what a server proves itself with. It is kept in the database, so that it
// is backed up and encrypted with it, and clients recognise a restored database.
type identity struct{ Cert, Key []byte }

const identityKey = "identity"

func ensureIdentity(tx *engine.Tx) (identity, error) {
	id, ok, err := kv.Get[identity](tx, kv.Meta, identityKey)
	if ok || err != nil {
		return id, err
	}
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return id, err
	}
	// Clients compare the whole certificate, so its names and dates do not matter.
	t := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "AUREX"},
		NotBefore:    time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2120, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	if id.Cert, err = x509.CreateCertificate(rand.Reader, t, t, &private.PublicKey, private); err != nil {
		return id, err
	}
	if id.Key, err = x509.MarshalPKCS8PrivateKey(private); err != nil {
		return id, err
	}
	return id, kv.Put(tx, kv.Meta, identityKey, id)
}

func (id identity) fingerprint() string {
	sum := sha256.Sum256(id.Cert)
	return hex.EncodeToString(sum[:])
}

// Identity returns the certificate for serving the database on a network, and its
// fingerprint, by which clients know it.
func (db *DB) Identity() (cert tls.Certificate, fingerprint string, err error) {
	if db.of != nil {
		return db.of.root.Identity()
	}
	var id identity
	var ok bool
	err = db.eng.View(func(tx *engine.Tx) (err error) { id, ok, err = kv.Get[identity](tx, kv.Meta, identityKey); return err })
	if err == nil && !ok {
		err = db.eng.Update(func(tx *engine.Tx) (err error) { id, err = ensureIdentity(tx); return err })
	}
	if err != nil {
		return cert, "", err
	}
	private, err := x509.ParsePKCS8PrivateKey(id.Key)
	if err != nil {
		return cert, "", fmt.Errorf("%w: server identity: %v", engine.ErrCorrupt, err)
	}
	return tls.Certificate{Certificate: [][]byte{id.Cert}, PrivateKey: private}, id.fingerprint(), nil
}

// at is where clients find the server, as far as it knows.
func (db *DB) at() string {
	if db.of != nil {
		return db.of.root.at()
	}
	if len(db.hosts) > 0 {
		return strings.Join(db.hosts, ",")
	}
	return "localhost:" + DefaultPort
}

// notLocked keeps statements for the owner of the database from the agents that use it.
func (s *Session) notLocked(what string) error {
	if s.locked {
		return fmt.Errorf("this session is locked to agent %s and cannot %s", aql.Name(s.st.agent.Name), what)
	}
	return s.notSandboxed(what)
}

func (s *Session) access(tx *engine.Tx, st aql.Statement, now time.Time) (*Result, error) {
	switch st := st.(type) {
	case aql.CreateToken:
		if err := s.notLocked("create tokens"); err != nil {
			return nil, err
		}
		var secret string
		var err error
		who, login := aql.Name(st.Agent), st.Agent
		if st.Copy {
			if s.db.of != nil {
				return nil, errOutside("a copy has every tenant")
			}
			who, login = "copying the database", "copy"
			secret, err = agent.CreateCopyToken(tx, now)
		} else if st.Host {
			if s.db.of != nil {
				return nil, errOutside("a tenant has no tenants")
			}
			who, login = "keeping tenants here", "host"
			secret, err = agent.CreateHostToken(tx, now)
		} else {
			secret, err = agent.CreateToken(tx, s.db.id(), st.Agent, now)
		}
		if err != nil {
			return nil, err
		}
		var id identity
		err = tx.Within("", func() (err error) { id, err = ensureIdentity(tx); return err }) // one server serves all
		if err != nil {
			return nil, err
		}
		r := &Result{Columns: []string{"token", "address"}, Message: "created a token for " + who}
		address := url.URL{
			Scheme: "aurex", User: url.UserPassword(login, secret),
			Host: cmp.Or(s.servers, s.db.at()), RawQuery: "cert=" + id.fingerprint(),
		}
		r.row(secret, address.String())
		if st.Copy {
			r.note("this is shown only once; whoever has it can read everything in the database, in all tenants")
			r.note("on the other computer, run: aurex-cli -db ADDRESS follow FOLDER")
			return r, nil
		}
		if st.Host {
			r.note("this is shown only once; whoever has it can read, change and drop every tenant that is here for another database, but nothing else")
			r.note("in the other database, run: ADD SHARD name AT \"ADDRESS\"")
			return r, nil
		}
		r.note("this is shown only once; whoever has it can act as %s", who)
		return r, nil
	case aql.RevokeTokens:
		if err := s.notLocked("revoke tokens"); err != nil {
			return nil, err
		}
		if st.Copy {
			n, err := agent.RevokeCopyTokens(tx)
			return say("revoked %s for copying the database", plural(n, "token")), err
		}
		if st.Host {
			n, err := agent.RevokeHostTokens(tx)
			return say("revoked %s for keeping tenants here", plural(n, "token")), err
		}
		n, err := agent.RevokeTokens(tx, st.Agent)
		return say("revoked %s for %s", plural(n, "token"), aql.Name(st.Agent)), err
	case aql.LimitAgent:
		if err := s.notLocked("set limits"); err != nil {
			return nil, err
		}
		l, err := agent.SetLimits(tx, st)
		if err != nil {
			return nil, err
		}
		s.relimit = true
		if l == (agent.Limits{}) {
			return say("agent %s has no limits", aql.Name(st.Agent)), nil
		}
		return say("agent %s is limited to %s", aql.Name(st.Agent), l), nil
	case aql.Grant:
		if err := s.notLocked("change permissions"); err != nil {
			return nil, err
		}
		for _, on := range st.On {
			if on.Collection == "" || st.Revoke {
				continue
			}
			if ok, err := record.Exists(tx, on.Collection); err != nil {
				return nil, err
			} else if !ok {
				return nil, fmt.Errorf("collection %s does not exist", aql.Name(on.Collection))
			}
		}
		a, err := agent.Grant(tx, st)
		if err != nil {
			return nil, err
		}
		s.relimit = true
		return say("agent %s may %s", aql.Name(a.Name), a.Permissions()), nil
	case aql.Backup:
		if err := s.notLocked("make backups"); err != nil {
			return nil, err
		}
		if s.db.of != nil {
			return nil, errOutside("BACKUP copies every tenant")
		}
		if tx.Writable() {
			return nil, errors.New("BACKUP cannot be used inside BEGIN")
		}
		n, err := tx.Backup(st.To, nil)
		if err != nil {
			return nil, fmt.Errorf("backup: %w", err)
		}
		return say("backed up to %s (%.1f MB)", st.To, float64(n)/(1<<20)), nil
	case aql.PruneHistory:
		if err := s.notLocked("prune history"); err != nil {
			return nil, err
		}
		n, of, err := cognitive.Prune(tx, st.Before, now)
		if err != nil {
			return nil, err
		}
		if _, err := agent.PruneEvents(tx, st.Before); err != nil {
			return nil, err
		}
		r := say("removed %s of %s from before %s", plural(n, "replaced version"), plural(of, "claim"), st.Before.Format(time.RFC3339))
		if n > 0 {
			r.note("the space is used again; to make the file smaller, stop AUREX and run: aurex-cli -db DIR compact")
		}
		return r, nil
	}
	return nil, fmt.Errorf("unhandled statement %T", st)
}

// Compact rewrites a database that nothing has open so that its file has no unused space,
// and returns the size in bytes before and after. Collections made by an earlier version
// also get the shorter keys that new ones have, and relations their shorter form.
func Compact(dir string, o Options) (before, after int64, err error) {
	eng, err := engine.Open(dir, o.Engine)
	if err != nil {
		return 0, 0, err
	}
	before, err = eng.Size()
	if err == nil {
		err = shorten(eng)
	}
	if err = errors.Join(err, eng.Close()); err != nil {
		return 0, 0, err
	}
	_, after, err = engine.Compact(dir, o.Engine)
	return before, after, err
}

// shorten does one collection at a time, so an interruption leaves each of them whole.
func shorten(eng *engine.DB) error {
	err := eng.Update(func(tx *engine.Tx) error {
		if err := router.Rewrite(tx); err != nil {
			return err
		}
		if err := tx.DropCollection(kv.Origins); !errors.Is(err, engine.ErrNoCollection) {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	var names []string
	err = eng.View(func(tx *engine.Tx) (err error) {
		names, err = record.Earlier(tx)
		return err
	})
	for _, name := range names {
		if err != nil {
			break
		}
		err = eng.Update(func(tx *engine.Tx) error { return record.Shorten(tx, name) })
	}
	return err
}

// CopyTo writes a copy of the database to a folder, with another encryption key, or none
// if key is empty. To keep the same key, use BACKUP TO.
func (db *DB) CopyTo(dir string, key []byte) error {
	if key == nil {
		key = []byte{}
	}
	if db.of != nil {
		return errOutside("CopyTo copies every tenant")
	}
	return db.eng.View(func(tx *engine.Tx) error { _, err := tx.Backup(dir, key); return err })
}

// limiter holds agents to their limits. Those without any cost one atomic read.
type limiter struct {
	mu    sync.Mutex
	usage map[string]*usage
}

type usage struct {
	left float64 // statements
	at   time.Time
}

// loadLimits puts into effect what was committed about agents and tenants.
func (db *DB) loadLimits() error {
	// One at a time, so that nothing older replaces something newer.
	db.loading.Lock()
	defer db.loading.Unlock()
	m := map[string]agent.Agent{}
	err := db.eng.View(func(tx *engine.Tx) error {
		as, err := agent.List(tx)
		if err != nil {
			return err
		}
		for _, a := range as {
			if a.Restricted || a.Limits != (agent.Limits{}) {
				m[a.Name] = a
			}
		}
		if db.of != nil {
			return nil
		}
		ts, err := agent.Tenants(tx)
		if err == nil {
			db.tenants.update(ts)
		}
		return err
	})
	if err == nil {
		db.rules.Store(&m)
	}
	return err
}

// bound is what holds a session back: its agent's limits, or its tenant's.
type bound struct {
	who, key string
	agent.Limits
}

func (s *Session) bounds() (out []bound) {
	name := s.st.agent.Name
	if l := (*s.db.rules.Load())[name].Limits; l != (agent.Limits{}) {
		out = append(out, bound{"agent " + aql.Name(name), name, l})
	}
	if t := s.db.of; t != nil {
		if now := t.now.Load(); now.Limits != (agent.Limits{}) {
			out = append(out, bound{"tenant " + aql.Name(now.Name), "", now.Limits})
		}
	}
	return out
}

// allow counts a statement against a limit for each minute, which refills steadily.
func (l *limiter) allow(b bound, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	most := float64(b.Statements)
	u := l.usage[b.key]
	if u == nil {
		if l.usage == nil {
			l.usage = map[string]*usage{}
		}
		u = &usage{left: most, at: now}
		l.usage[b.key] = u
	}
	if d := now.Sub(u.at); d > 0 {
		u.left, u.at = u.left+most*d.Minutes(), now
	}
	u.left = min(u.left, most)
	if u.left < 1 {
		wait := math.Ceil((1 - u.left) / most * 60)
		return fmt.Errorf("%s has reached its limit of %d statements per minute; try again in %.0f s", b.who, b.Statements, wait)
	}
	u.left--
	return nil
}

// limited checks the limits on a session before a statement.
func (s *Session) limited(st aql.Statement) error {
	switch st.(type) {
	case aql.Commit, aql.Rollback, aql.LimitAgent, aql.LimitTenant, aql.UseTenant:
		return nil
	}
	for _, b := range s.bounds() {
		if b.Seconds > 0 && s.tx != nil && time.Since(s.began) > time.Duration(b.Seconds)*time.Second {
			return b.tooLong()
		}
		if b.Statements > 0 {
			if err := s.db.limiter.allow(b, s.db.now()); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b bound) tooLong() error {
	return fmt.Errorf("%s is limited to %d seconds for a statement or transaction", b.who, b.Seconds)
}

// timed is ctx with the limit on time. explain says why it ended.
func (s *Session) timed(ctx context.Context) (c context.Context, cancel func(), explain func(error) error) {
	var least bound
	for _, b := range s.bounds() {
		if b.Seconds > 0 && (least.Seconds == 0 || b.Seconds < least.Seconds) {
			least = b
		}
	}
	if least.Seconds == 0 {
		return ctx, func() {}, func(err error) error { return err }
	}
	until := time.Now()
	if s.tx != nil {
		until = s.began
	}
	c, cancel = context.WithDeadline(ctx, until.Add(time.Duration(least.Seconds)*time.Second))
	return c, cancel, func(err error) error {
		if errors.Is(err, engine.ErrStopped) && ctx.Err() == nil {
			return least.tooLong()
		}
		return err
	}
}
