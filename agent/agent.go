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

const (
	Assigned = "assigned"
	Running  = "running"
	Done     = "done"
)

// Task is work that outlives the process doing it. Epoch counts how many times
// it has been taken up; only the latest holder may report progress.
type Task struct {
	ID, Title, Agent string
	State            string
	Epoch            uint64
	Checkpoint       string
	Result           string
	At               time.Time // last change
}

func getTask(tx *engine.Tx, id string) (Task, error) {
	t, ok, err := kv.Get[Task](tx, kv.Tasks, id)
	if err == nil && !ok {
		err = fmt.Errorf("task %s does not exist", id)
	}
	return t, err
}

func Assign(tx *engine.Tx, title, to string, now time.Time) (Task, error) {
	if _, err := Get(tx, to); err != nil {
		return Task{}, err
	}
	s, err := kv.Next(tx, now)
	if err != nil {
		return Task{}, err
	}
	t := Task{ID: fmt.Sprintf("t%d", s.Seq), Title: title, Agent: to, State: Assigned, At: s.At}
	return t, kv.Put(tx, kv.Tasks, t.ID, t)
}

// Resume takes up a task from its last checkpoint and shuts out any earlier
// holder, which may be a crashed worker that is not really dead.
func Resume(tx *engine.Tx, id, agent string, now time.Time) (Task, error) {
	t, err := getTask(tx, id)
	if err != nil {
		return t, err
	}
	if t.Agent != agent {
		return t, fmt.Errorf("task %s is assigned to %s, not %s", id, aql.Name(t.Agent), aql.Name(agent))
	}
	if t.State == Done {
		return t, fmt.Errorf("task %s is already done", id)
	}
	t.State, t.Epoch, t.At = Running, t.Epoch+1, now.UTC()
	return t, kv.Put(tx, kv.Tasks, id, t)
}

// Report saves progress, or the result if done is set. epoch is what Resume
// returned to the caller, or 0 if it has not resumed the task.
func Report(tx *engine.Tx, id, agent string, epoch uint64, text string, done bool, now time.Time) error {
	t, err := getTask(tx, id)
	switch {
	case err != nil:
		return err
	case t.Agent != agent:
		return fmt.Errorf("task %s is assigned to %s, not %s", id, aql.Name(t.Agent), aql.Name(agent))
	case epoch == 0:
		return fmt.Errorf("RESUME %s in this session first", id)
	case t.Epoch != epoch:
		return fmt.Errorf("task %s has been resumed by another session; stop working on it", id)
	case t.State == Done:
		return fmt.Errorf("task %s is already done", id)
	}
	t.At = now.UTC()
	if done {
		t.State, t.Result = Done, text
	} else {
		t.Checkpoint = text
	}
	return kv.Put(tx, kv.Tasks, id, t)
}

func Tasks(tx *engine.Tx) (out []Task, err error) {
	err = kv.Scan(tx, kv.Tasks, "", func(_ string, t Task) error { out = append(out, t); return nil })
	return out, err
}
