package aurex

import (
	"fmt"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

// rules is what holds this session's agent back, as last committed.
func (s *Session) rules() agent.Agent { return (*s.db.rules.Load())[s.st.agent.Name] }

// do runs a statement within what its agent may do and the space it may use. Every
// statement that reads or changes anything comes through here.
func (s *Session) do(tx *engine.Tx, st aql.Statement, now time.Time) (*Result, error) {
	tx.Now = now
	a := s.rules()
	if a.Restricted {
		if err := s.permit(a, st); err != nil {
			return nil, err
		}
		// Queries reach other collections by joining, by references and by queries within
		// them, so reading is checked where they are opened.
		tx.Allow = func(c string) error { return may(a, "read", agent.On(c), aql.Name(c)) }
		defer func() { tx.Allow = nil }()
	}
	var tenant agent.Tenant
	if s.db.of != nil {
		tenant = *s.db.of.now.Load()
	}
	if a.Space == 0 && tenant.Space == 0 || !tx.Writable() || readOnly(st) {
		return s.run(tx, st, now)
	}
	// What others changed in this transaction is written first, so as not to count here.
	before, err := tx.Grown()
	if err != nil {
		return nil, err
	}
	r, err := s.run(tx, st, now)
	if err != nil {
		return r, err
	}
	after, err := tx.Grown()
	if err != nil || after == before {
		return r, err
	}
	if tenant.Space > 0 && after > before {
		used, err := agent.Used(tx)
		if err != nil {
			return nil, err
		}
		if used+after > tenant.Space {
			return nil, tenant.Full()
		}
	}
	if a.Space > 0 {
		if err := agent.UseSpace(tx, a, after-before); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func may(a agent.Agent, do, key, what string) error {
	if r := a.Rights[key]; do == "read" && r.Read || do == "write" && r.Write {
		return nil
	}
	return fmt.Errorf("agent %s has no permission to %s %s", aql.Name(a.Name), do, what)
}

// permit checks a statement of a restricted agent. What is not listed is refused, so that
// a new kind of statement is not allowed by being forgotten.
func (s *Session) permit(a agent.Agent, st aql.Statement) error {
	know := func(do string) error { return may(a, do, agent.Knowledge, "knowledge") }
	relate := func(do string) error { return may(a, do, agent.Relations, "relations") }
	records := func(do, c string) error { return may(a, do, agent.On(c), aql.Name(c)) }
	// A claim can rest only on records its agent can see.
	premises := func(refs []aql.RecordRef) error {
		if err := know("write"); err != nil {
			return err
		}
		for _, r := range refs {
			if err := records("read", r.Collection); err != nil {
				return err
			}
		}
		return nil
	}
	// Which records are changed tells what is in them, unless it is all of them.
	change := func(c string, reads bool) error {
		if err := records("write", c); err != nil || !reads {
			return err
		}
		return records("read", c)
	}
	switch st := st.(type) {
	case aql.Remember:
		return premises(st.Records)
	case aql.Decide:
		return premises(st.Records)
	case aql.Revise:
		return premises(st.Records)
	case aql.Confirm, aql.Validate, aql.Invalidate, aql.Embed:
		return know("write")
	case aql.Reconcile:
		if st.Prefer != "" {
			if err := know("write"); err != nil {
				return err
			}
		}
		return know("read")
	case aql.Recall, aql.Why, aql.History:
		return know("read")
	case aql.Impact:
		if st.Record != nil {
			if err := records("read", st.Record.Collection); err != nil {
				return err
			}
		}
		return know("read")
	case aql.Connect, aql.Disconnect:
		return relate("write")
	case aql.Trace, aql.Path:
		return relate("read")
	case aql.Find, aql.Query:
		return nil // see do
	case aql.InsertQuery:
		return records("write", st.Collection)
	case aql.UpdateQuery:
		return change(st.Collection, true)
	case aql.RemoveQuery:
		return change(st.Collection, st.Where != nil)
	case aql.Insert:
		return records("write", st.Collection)
	case aql.Update:
		return change(st.Collection, st.Where != nil || len(st.From) > 0)
	case aql.Remove:
		return change(st.Collection, st.Where != nil)
	case aql.Explain:
		switch q := st.Statement.(type) {
		case aql.Update:
			return records("read", q.Collection)
		case aql.Remove:
			return records("read", q.Collection)
		case aql.UpdateQuery:
			return records("read", q.Collection)
		case aql.RemoveQuery:
			return records("read", q.Collection)
		}
		return s.permit(a, st.Statement)
	case aql.Branch, aql.Use, aql.Resume, aql.Checkpoint, aql.Complete, aql.StartAction, aql.EndAction, aql.NextTask, aql.FailTask, aql.ReleaseTask, aql.TaskHistory:
		return nil // tasks check whose they are
	case aql.Discard:
		return nil // see branching, which knows whose the branch is
	case aql.Inspect:
		switch st.What {
		case "AGENTS", "TASKS", "ACTIONS", "COLLECTIONS": // which show only what concerns it
			return nil
		case "BRANCHES", "MODEL", "ROUTER", "VIEWS", "TRIGGERS":
			return nil
		case "CONFLICTS", "DECISIONS", "SOURCES":
			return know("read")
		case "GRAPH", "ENTITIES":
			return relate("read")
		}
		return fmt.Errorf("agent %s has no permission to INSPECT %s", aql.Name(a.Name), st.What)
	}
	return fmt.Errorf("agent %s may only %s, and this needs an agent that may do everything", aql.Name(a.Name), a.Permissions())
}

// shows reports whether this session may see what belongs to an agent.
func (s *Session) shows(name string) bool { return !s.rules().Restricted || name == s.st.agent.Name }

func (s *Session) ownActions(tx *engine.Tx, as []agent.Action) ([]agent.Action, error) {
	if !s.rules().Restricted {
		return as, nil
	}
	ts, err := agent.Tasks(tx)
	if err != nil {
		return nil, err
	}
	mine := map[string]bool{}
	for _, t := range ts {
		mine[t.ID] = s.shows(t.Agent)
	}
	var out []agent.Action
	for _, x := range as {
		if mine[x.Task] {
			out = append(out, x)
		}
	}
	return out, nil
}
