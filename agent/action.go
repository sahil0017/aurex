package agent

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// States of an action.
const (
	Started  = "started"
	Finished = "finished"
	Failed   = "failed"
	// Unsure is a started action that has to be looked into: whoever started it may have
	// stopped before doing it, or after. It is what others see, and is not stored.
	Unsure = "unsure"
)

// Action is something a task does outside the database, such as sending an email. It is
// recorded before it is done and again afterwards. The database cannot make the two one
// step, but it can tell the next worker which actions need no repeating, and which it
// cannot be sure of.
type Action struct {
	Task, Name string `json:"-"`
	// Key is the same at each attempt, and different for every other action. Services
	// that accept such a key ignore repeats themselves.
	Key      string
	State    string
	Attempts int
	Text     string `json:",omitempty"` // the result, or why it failed
	At       time.Time
}

const maxActionName = 500

func getAction(tx *engine.Tx, task, name string) (Action, bool, error) {
	a, ok, err := kv.Get[Action](tx, kv.Actions, kv.Key(task, name))
	a.Task, a.Name = task, name
	return a, ok, err
}

func (a Action) put(tx *engine.Tx) error {
	return kv.Put(tx, kv.Actions, kv.Key(a.Task, a.Name), a)
}

// holds checks that a session is the one working on a task.
func holds(tx *engine.Tx, id, agent string, epoch uint64) (Task, error) {
	t, err := getTask(tx, id)
	switch {
	case err != nil:
		return t, err
	case t.Agent != agent:
		return t, fmt.Errorf("task %s is assigned to %s, not %s", id, aql.Name(t.Agent), aql.Name(agent))
	case epoch == 0:
		return t, fmt.Errorf("RESUME %s in this session first", id)
	case t.Epoch != epoch:
		return t, fmt.Errorf("task %s has been resumed by another session; stop working on it", id)
	case t.State == Done:
		return t, fmt.Errorf("task %s is already done", id)
	}
	return t, nil
}

// StartAction says whether to do an action now, having recorded that it is about to be
// done. If not, the action's State says why: it is finished, or it is unsure and again
// was not given.
func StartAction(tx *engine.Tx, q aql.StartAction, agent string, epoch uint64, now time.Time) (a Action, perform bool, err error) {
	if _, err := holds(tx, q.Task, agent, epoch); err != nil {
		return a, false, err
	}
	if q.Name == "" || len(q.Name) > maxActionName {
		return a, false, fmt.Errorf("the name of an action must have 1 to %d bytes", maxActionName)
	}
	a, ok, err := getAction(tx, q.Task, q.Name)
	if err != nil {
		return a, false, err
	}
	switch {
	case !ok:
		b := make([]byte, 16)
		rand.Read(b)
		a.Key = hex.EncodeToString(b)
	case a.State == Finished:
		return a, false, nil
	case a.State == Started && !q.Again:
		a.State = Unsure
		return a, false, nil
	}
	a.State, a.Text, a.At = Started, "", now.UTC()
	a.Attempts++
	return a, true, a.put(tx)
}

// EndAction records how an action that was started turned out.
func EndAction(tx *engine.Tx, q aql.EndAction, agent string, epoch uint64, now time.Time) error {
	if _, err := holds(tx, q.Task, agent, epoch); err != nil {
		return err
	}
	a, ok, err := getAction(tx, q.Task, q.Name)
	switch {
	case err != nil:
		return err
	case !ok:
		return fmt.Errorf("action %s of %s was not started", aql.Quote(q.Name), q.Task)
	case a.State == Finished && !q.Failed: // the reply to the first may have been lost
		return nil
	case a.State != Started:
		return fmt.Errorf("action %s of %s is already %s", aql.Quote(q.Name), q.Task, a.State)
	}
	a.State, a.Text, a.At = Finished, q.Text, now.UTC()
	if q.Failed {
		a.State = Failed
	}
	return a.put(tx)
}

// Actions lists the actions of a task, or of all.
func Actions(tx *engine.Tx, task string) (out []Action, err error) {
	prefix := ""
	if task != "" {
		if _, err := getTask(tx, task); err != nil {
			return nil, err
		}
		prefix = kv.Key(task, "")
	}
	err = kv.Scan(tx, kv.Actions, prefix, func(k string, a Action) error {
		a.Task, a.Name, _ = strings.Cut(k, "\x00")
		out = append(out, a)
		return nil
	})
	return out, err
}

// Unfinished names a task's actions that were started and not ended.
func Unfinished(tx *engine.Tx, task string) (names []string, err error) {
	as, err := Actions(tx, task)
	for _, a := range as {
		if a.State == Started {
			names = append(names, aql.Quote(a.Name))
		}
	}
	return names, err
}
