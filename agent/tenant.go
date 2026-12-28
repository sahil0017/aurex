package agent

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// Tenant is a database within the database. What it holds is in an engine space named by
// its id, which is never given to another, even one of the same name.
type Tenant struct {
	Name, ID string
	At       time.Time
	Limits
	Shard string `json:",omitempty"` // which has it, if that is not this database
	For   string `json:",omitempty"` // the database that has this tenant here, if that is another
}

// NewTenantID returns an id that no tenant of any database has.
func NewTenantID() string { return strings.ToLower(rand.Text()[:16]) }

// IsTenantID reports whether an id that came from elsewhere is such as NewTenantID gives.
func IsTenantID(id string) bool {
	return len(id) == 16 && strings.Trim(id, "abcdefghijklmnopqrstuvwxyz234567") == ""
}

func tenantKey(name string) string { return kv.Key("tenant", name) }

func GetTenant(tx *engine.Tx, name string) (Tenant, error) {
	t, ok, err := kv.Get[Tenant](tx, kv.Meta, tenantKey(name))
	if err == nil && !ok {
		err = fmt.Errorf("tenant %s does not exist", aql.Name(name))
	}
	return t, err
}

func Tenants(tx *engine.Tx) (out []Tenant, err error) {
	err = kv.Scan(tx, kv.Meta, tenantKey(""), func(_ string, t Tenant) error { out = append(out, t); return nil })
	return out, err
}

// CreateTenant records a tenant with a name and an id. Its space is still empty.
func CreateTenant(tx *engine.Tx, t Tenant, now time.Time) (Tenant, error) {
	if _, ok, err := kv.Get[Tenant](tx, kv.Meta, tenantKey(t.Name)); err != nil {
		return Tenant{}, err
	} else if ok {
		return Tenant{}, fmt.Errorf("tenant %s already exists", aql.Name(t.Name))
	}
	s, err := kv.Next(tx, now)
	if err != nil {
		return Tenant{}, err
	}
	t.At = s.At
	return t, kv.Put(tx, kv.Meta, tenantKey(t.Name), t)
}

// DropTenant removes a tenant and everything it holds.
func DropTenant(tx *engine.Tx, name string) error {
	t, err := GetTenant(tx, name)
	if err != nil {
		return err
	}
	if t.Shard != "" {
		return errElsewhere
	}
	if err := tx.DropSpace(t.ID); err != nil {
		return err
	}
	return ForgetTenant(tx, name, t.ID)
}

var errElsewhere = errors.New("the tenant is on another shard")

// ForgetTenant removes only the record of a tenant, unless another has the name by now.
func ForgetTenant(tx *engine.Tx, name, id string) error {
	if t, err := GetTenant(tx, name); err != nil || t.ID != id {
		return err
	}
	c, err := tx.Collection(kv.Meta)
	if err != nil {
		return err
	}
	return c.Delete([]byte(tenantKey(name)))
}

func LimitTenant(tx *engine.Tx, q aql.LimitTenant) (Limits, error) {
	t, err := GetTenant(tx, q.Tenant)
	if err != nil {
		return Limits{}, err
	}
	t.Limits = Limits{q.Statements, q.Seconds, q.Space}
	return t.Limits, kv.Put(tx, kv.Meta, tenantKey(t.Name), t)
}

const usedKey = "space used"

// Used is how much space the tenant whose space the transaction is in took, in bytes, when
// the transaction began.
func Used(tx *engine.Tx) (int64, error) {
	n, _, err := kv.Get[int64](tx, kv.Meta, usedKey)
	return n, err
}

// CountUsed adds what a transaction, about to commit, took since from, which is what
// tx.Grown said when it came to the tenant's space.
func CountUsed(tx *engine.Tx, from int64) error {
	before, err := Used(tx)
	if err != nil {
		return err
	}
	// Writing the number down may itself take a page.
	for counted := int64(0); err == nil; {
		var now int64
		if now, err = tx.Grown(); err != nil || now-from == counted {
			break
		}
		counted = now - from
		err = kv.Put(tx, kv.Meta, usedKey, before+counted)
	}
	return err
}

// Full is the error for a tenant that a statement would take beyond its limit.
func (t Tenant) Full() error {
	return fmt.Errorf("tenant %s has reached its limit of %s of space; it can still read, and remove what it no longer needs", aql.Name(t.Name), size(t.Space))
}

// Describe is what holds a tenant back.
func (t Tenant) Describe() string { return t.Limits.String() }
