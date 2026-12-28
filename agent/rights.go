package agent

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// Right is what a restricted agent may do with one thing.
type Right struct {
	Read  bool `json:",omitempty"`
	Write bool `json:",omitempty"`
}

// What rights are for, besides collections.
const (
	Knowledge = "knowledge"
	Relations = "relations"
)

// On names a collection among an agent's rights.
func On(collection string) string { return "collection " + collection }

func key(t aql.Target) string {
	switch t.What {
	case "KNOWLEDGE":
		return Knowledge
	case "RELATIONS":
		return Relations
	}
	return On(t.Collection)
}

// Grant changes what an agent may do. An agent may do everything until REVOKE ALL.
func Grant(tx *engine.Tx, q aql.Grant) (Agent, error) {
	a, err := Get(tx, q.Agent)
	if err != nil {
		return a, err
	}
	name := aql.Name(a.Name)
	switch {
	case a.Name == Default:
		return a, fmt.Errorf("agent %s looks after the database, so it always may do everything", name)
	case q.All:
		a.Restricted, a.Rights = q.Revoke, nil
	case !a.Restricted:
		if q.Revoke {
			return a, fmt.Errorf("agent %s may do everything; use REVOKE ALL FROM %[1]s first, and then GRANT what it needs", name)
		}
		return a, fmt.Errorf("agent %s may already do everything; to allow it only some things, use REVOKE ALL FROM %[1]s first", name)
	default:
		a.Rights = maps.Clone(a.Rights)
		if a.Rights == nil {
			a.Rights = map[string]Right{}
		}
		for _, t := range q.On {
			k := key(t)
			r := a.Rights[k]
			if q.Read {
				r.Read = !q.Revoke
			}
			if q.Write {
				r.Write = !q.Revoke
			}
			if a.Rights[k] = r; r == (Right{}) {
				delete(a.Rights, k)
			}
		}
	}
	return a, kv.Put(tx, kv.Agents, a.Name, a)
}

// Forget removes the rights to a collection that is dropped.
func Forget(tx *engine.Tx, collection string) error {
	as, err := List(tx)
	if err != nil {
		return err
	}
	for _, a := range as {
		if _, ok := a.Rights[On(collection)]; ok {
			delete(a.Rights, On(collection))
			if err := kv.Put(tx, kv.Agents, a.Name, a); err != nil {
				return err
			}
		}
	}
	return nil
}

// Permissions describes what an agent may do.
func (a Agent) Permissions() string {
	if !a.Restricted {
		return "do everything"
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(a.Rights)) {
		r, what := a.Rights[k], ""
		switch {
		case r.Read && r.Write:
			what = "read and write "
		case r.Read:
			what = "read "
		default:
			what = "write "
		}
		if c, ok := strings.CutPrefix(k, On("")); ok {
			k = aql.Name(c)
		}
		parts = append(parts, what+k)
	}
	if parts == nil {
		return "do nothing until something is granted"
	}
	return strings.Join(parts, ", ")
}

func size(bytes int64) string {
	if bytes >= 1<<30 && bytes%(1<<30) == 0 {
		return fmt.Sprintf("%d GB", bytes>>30)
	}
	return fmt.Sprintf("%d MB", bytes>>20)
}

// Describe is what holds an agent back, and how much space it has used.
func (a Agent) Describe(used int64) string {
	s := a.Limits.String()
	if a.Space > 0 {
		s += fmt.Sprintf(" (%.1f MB used)", float64(used)/(1<<20))
	}
	return s
}

func spaceKey(name string) string { return kv.Key("space", name) }

// Space is how much an agent has added since its space was first limited, in bytes.
func Space(tx *engine.Tx, name string) (int64, error) {
	n, _, err := kv.Get[int64](tx, kv.Meta, spaceKey(name))
	return n, err
}

// UseSpace counts what a statement added, or freed if negative. It refuses to add
// beyond the limit.
func UseSpace(tx *engine.Tx, a Agent, grown int64) error {
	n, err := Space(tx, a.Name)
	if err != nil {
		return err
	}
	if n = max(0, n+grown); grown > 0 && n > a.Space {
		return fmt.Errorf("agent %s has reached its limit of %s of space; it can still read, and remove what it no longer needs", aql.Name(a.Name), size(a.Space))
	}
	return kv.Put(tx, kv.Meta, spaceKey(a.Name), n)
}

func forgetSpace(tx *engine.Tx, name string) error {
	c, err := tx.Collection(kv.Meta)
	if err != nil {
		return err
	}
	if _, ok, err := kv.Get[int64](tx, kv.Meta, spaceKey(name)); err != nil || !ok {
		return err
	}
	return c.Delete([]byte(spaceKey(name)))
}
