package aurex

import (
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
// the token's agent, and ends when the token is revoked.
func (db *DB) Login(token string) (*Session, error) {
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

func ensureIdentity(tx *engine.Tx) (identity, error) {
	const key = "identity"
	id, ok, err := kv.Get[identity](tx, kv.Meta, key)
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
	return id, kv.Put(tx, kv.Meta, key, id)
}

func (id identity) fingerprint() string {
	sum := sha256.Sum256(id.Cert)
	return hex.EncodeToString(sum[:])
}

// Identity returns the certificate for serving the database on a network, and its
// fingerprint, by which clients know it.
func (db *DB) Identity() (cert tls.Certificate, fingerprint string, err error) {
	var id identity
	if err = db.eng.Update(func(tx *engine.Tx) (err error) { id, err = ensureIdentity(tx); return err }); err != nil {
		return cert, "", err
	}
	private, err := x509.ParsePKCS8PrivateKey(id.Key)
	if err != nil {
		return cert, "", fmt.Errorf("%w: server identity: %v", engine.ErrCorrupt, err)
	}
	return tls.Certificate{Certificate: [][]byte{id.Cert}, PrivateKey: private}, id.fingerprint(), nil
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
		secret, err := agent.CreateToken(tx, st.Agent, now)
		if err != nil {
			return nil, err
		}
		id, err := ensureIdentity(tx)
		if err != nil {
			return nil, err
		}
		r := &Result{Columns: []string{"token", "address"}, Message: "created a token for " + aql.Name(st.Agent)}
		r.row(secret, "aurex://"+secret+"@localhost:"+DefaultPort+"?cert="+id.fingerprint())
		r.note("this is shown only once; whoever has it can act as %s", aql.Name(st.Agent))
		return r, nil
	case aql.RevokeTokens:
		if err := s.notLocked("revoke tokens"); err != nil {
			return nil, err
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
	case aql.Backup:
		if err := s.notLocked("make backups"); err != nil {
			return nil, err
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

func (db *DB) loadLimits() error {
	m := map[string]agent.Limits{}
	err := db.eng.View(func(tx *engine.Tx) error {
		as, err := agent.List(tx)
		for _, a := range as {
			if a.Limits != (agent.Limits{}) {
				m[a.Name] = a.Limits
			}
		}
		return err
	})
	if err == nil {
		db.limits.Store(&m)
	}
	return err
}

func (db *DB) limitsOf(name string) agent.Limits { return (*db.limits.Load())[name] }

// allow counts a statement against a limit for each minute, which refills steadily.
func (l *limiter) allow(name string, perMinute int, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	most := float64(perMinute)
	u := l.usage[name]
	if u == nil {
		if l.usage == nil {
			l.usage = map[string]*usage{}
		}
		u = &usage{left: most, at: now}
		l.usage[name] = u
	}
	if d := now.Sub(u.at); d > 0 {
		u.left, u.at = u.left+most*d.Minutes(), now
	}
	u.left = min(u.left, most)
	if u.left < 1 {
		wait := math.Ceil((1 - u.left) / most * 60)
		return fmt.Errorf("agent %s has reached its limit of %d statements per minute; try again in %.0f s", aql.Name(name), perMinute, wait)
	}
	u.left--
	return nil
}

// limited checks an agent's limits before a statement.
func (s *Session) limited(st aql.Statement) error {
	name := s.st.agent.Name
	l := s.db.limitsOf(name)
	if l == (agent.Limits{}) {
		return nil
	}
	switch st.(type) {
	case aql.Commit, aql.Rollback, aql.LimitAgent:
		return nil
	}
	if l.Seconds > 0 && s.tx != nil && time.Since(s.began) > time.Duration(l.Seconds)*time.Second {
		return tooLong(name, l)
	}
	if l.Statements > 0 {
		return s.db.limiter.allow(name, l.Statements, s.db.now())
	}
	return nil
}

func tooLong(name string, l agent.Limits) error {
	return fmt.Errorf("agent %s is limited to %d seconds for a statement or transaction", aql.Name(name), l.Seconds)
}

// timed is ctx with the agent's limit on time. explain says why it ended.
func (s *Session) timed(ctx context.Context) (c context.Context, cancel func(), explain func(error) error) {
	name := s.st.agent.Name
	l := s.db.limitsOf(name)
	if l.Seconds == 0 {
		return ctx, func() {}, func(err error) error { return err }
	}
	until := time.Now()
	if s.tx != nil {
		until = s.began
	}
	c, cancel = context.WithDeadline(ctx, until.Add(time.Duration(l.Seconds)*time.Second))
	return c, cancel, func(err error) error {
		if errors.Is(err, engine.ErrStopped) && ctx.Err() == nil {
			return tooLong(name, l)
		}
		return err
	}
}
