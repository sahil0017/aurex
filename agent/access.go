package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// ErrLogin does not say what was wrong.
var ErrLogin = errors.New("login refused: the token is wrong or has been revoked")

const (
	tokenPrefix = "aurex_"
	tokenTenant = "." // after a tenant's id
)

// TokenTenant returns the id of the tenant that a secret says it is for, or "".
func TokenTenant(secret string) string {
	id, _, ok := strings.Cut(strings.TrimPrefix(secret, tokenPrefix), tokenTenant)
	if !ok {
		return ""
	}
	return id
}

// token is stored under a hash of the secret, which cannot be worked out from it. The
// secret is random and long, so a plain hash is enough.
type token struct {
	Agent string
	At    time.Time
}

func tokenKey(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// CreateToken returns a new secret that logs in as an agent. It cannot be read again. That
// of a tenant's agent says which tenant, by its id, and is kept with the tenant.
func CreateToken(tx *engine.Tx, tenant, name string, now time.Time) (string, error) {
	if _, err := Get(tx, name); err != nil {
		return "", err
	}
	b := make([]byte, 32)
	rand.Read(b)
	if tenant != "" {
		tenant += tokenTenant
	}
	secret := tokenPrefix + tenant + base64.RawURLEncoding.EncodeToString(b)
	return secret, kv.Put(tx, kv.Tokens, tokenKey(secret), token{name, now.UTC()})
}

// Login returns the agent a secret belongs to.
func Login(tx *engine.Tx, secret string) (Agent, error) {
	if !strings.HasPrefix(secret, tokenPrefix) {
		return Agent{}, ErrLogin
	}
	t, ok, err := kv.Get[token](tx, kv.Tokens, tokenKey(secret))
	if err != nil {
		return Agent{}, err
	}
	if !ok {
		return Agent{}, ErrLogin
	}
	return Get(tx, t.Agent)
}

// RevokeTokens removes all of an agent's tokens and returns how many there were.
func RevokeTokens(tx *engine.Tx, name string) (int, error) {
	if _, err := Get(tx, name); err != nil {
		return 0, err
	}
	var keys []string
	err := kv.Scan(tx, kv.Tokens, "", func(k string, t token) error {
		if t.Agent == name {
			keys = append(keys, k)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	c, err := tx.Collection(kv.Tokens)
	if err != nil {
		return 0, err
	}
	for _, k := range keys {
		if err := c.Delete([]byte(k)); err != nil {
			return 0, err
		}
	}
	return len(keys), nil
}

// CountTokens returns how many tokens each agent has.
func CountTokens(tx *engine.Tx) (map[string]int, error) {
	n := map[string]int{}
	err := kv.Scan(tx, kv.Tokens, "", func(_ string, t token) error { n[t.Agent]++; return nil })
	return n, err
}

// Limits hold an agent back. 0 means no limit.
type Limits struct {
	Statements int   `json:",omitempty"` // each minute, in all sessions together
	Seconds    int   `json:",omitempty"` // for one statement, and for a whole transaction
	Space      int64 `json:",omitempty"` // bytes it may add, from when it was first limited
}

func (l Limits) String() string {
	var parts []string
	if l.Statements > 0 {
		parts = append(parts, fmt.Sprintf("%d statements per minute", l.Statements))
	}
	if l.Seconds > 0 {
		parts = append(parts, fmt.Sprintf("%d seconds", l.Seconds))
	}
	if l.Space > 0 {
		parts = append(parts, size(l.Space))
	}
	return strings.Join(parts, ", ")
}

func SetLimits(tx *engine.Tx, q aql.LimitAgent) (Limits, error) {
	a, err := Get(tx, q.Agent)
	if err != nil {
		return Limits{}, err
	}
	a.Limits = Limits{q.Statements, q.Seconds, q.Space}
	if a.Space == 0 {
		if err := forgetSpace(tx, a.Name); err != nil {
			return Limits{}, err
		}
	}
	return a.Limits, kv.Put(tx, kv.Agents, a.Name, a)
}
