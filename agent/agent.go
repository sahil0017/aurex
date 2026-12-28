// Package agent keeps the registry of agents and their resumable tasks.
package agent

import (
	"fmt"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// Default is the agent that exists in every database.
const Default = "user"

// Agent is an identity recorded on everything it writes. A sandboxed agent may
// change only branches it created.
type Agent struct {
	Name      string
	Sandboxed bool
	At        time.Time
	Limits
	// A restricted agent may do only what its Rights say.
	Restricted bool             `json:",omitempty"`
	Rights     map[string]Right `json:",omitempty"`
}

func Init(tx *engine.Tx, now time.Time) error {
	_, ok, err := kv.Get[Agent](tx, kv.Agents, Default)
	if err != nil || ok {
		return err
	}
	return kv.Put(tx, kv.Agents, Default, Agent{Name: Default, At: now.UTC()})
}

func Get(tx *engine.Tx, name string) (Agent, error) {
	a, ok, err := kv.Get[Agent](tx, kv.Agents, name)
	if err == nil && !ok {
		err = fmt.Errorf("agent %s is not registered", aql.Name(name))
	}
	return a, err
}

func Register(tx *engine.Tx, name string, sandboxed bool, now time.Time) error {
	if _, ok, err := kv.Get[Agent](tx, kv.Agents, name); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("agent %s is already registered", aql.Name(name))
	}
	return kv.Put(tx, kv.Agents, name, Agent{Name: name, Sandboxed: sandboxed, At: now.UTC()})
}

func List(tx *engine.Tx) (out []Agent, err error) {
	err = kv.Scan(tx, kv.Agents, "", func(_ string, a Agent) error { out = append(out, a); return nil })
	return out, err
}
