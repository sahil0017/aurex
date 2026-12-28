package aurex

import (
	"errors"
	"strings"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/cognitive"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

// builtin are the tables by which SQL reads what is not records. A collection or view of
// the same name comes first.
var builtin = map[string]func(s *Session, tx *engine.Tx, now time.Time) (record.Table, error){
	"knowledge": func(s *Session, tx *engine.Tx, now time.Time) (record.Table, error) {
		return s.claims(tx, aql.Recall{}, now)
	},
	"relations": (*Session).relations,
	"tasks":     (*Session).tasks,
	"events":    (*Session).events,
}

func (s *Session) env(tx *engine.Tx, now time.Time) record.Env {
	return record.Env{Tx: tx, Branch: s.st.branch, Now: now, Table: func(name string, finds aql.Statement) (record.Table, bool, error) {
		if q, ok := finds.(aql.Recall); ok {
			t, err := s.claims(tx, q, now)
			return t, true, err
		}
		if q, ok := finds.(aql.Trace); ok {
			t, err := s.traced(tx, q)
			return t, true, err
		}
		open := builtin[strings.ToLower(name)]
		if open == nil {
			return record.Table{}, false, nil
		}
		t, err := open(s, tx, now)
		return t, true, err
	}}
}

// fuller reports whether a statement failed because it needs a full query: it reads a view
// or a built-in table, or a query within it depends on the one around it.
func (s *Session) fuller(err error) bool {
	var simple *record.ErrSimple
	if errors.As(err, &simple) {
		return true
	}
	var unknown *record.ErrUnknown
	if !errors.As(err, &unknown) {
		return false
	}
	if builtin[strings.ToLower(unknown.Name)] != nil {
		return true
	}
	known := false
	look := func(tx *engine.Tx) (err error) { known, err = record.IsView(tx, unknown.Name); return err }
	if s.tx != nil {
		err = look(s.tx)
	} else {
		err = s.db.eng.View(look)
	}
	return err == nil && known
}

func stamp(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func (s *Session) mayRead(what string) error {
	if a := s.rules(); a.Restricted {
		return may(a, "read", what, map[string]string{agent.Knowledge: "knowledge", agent.Relations: "relations"}[what])
	}
	return nil
}

func (s *Session) claims(tx *engine.Tx, q aql.Recall, now time.Time) (record.Table, error) {
	t := record.Table{
		Name:  "what RECALL finds",
		Names: []string{"id", "subject", "attribute", "value", "kind", "confidence", "state", "source", "agent", "note", "at"},
		Kinds: []string{"TEXT", "TEXT", "TEXT", "", "TEXT", "FLOAT", "TEXT", "TEXT", "TEXT", "TEXT", "TIMESTAMP"},
	}
	t.Rows = func() ([][]any, error) {
		v, err := cognitive.NewView(tx, s.st.branch, now)
		if err != nil {
			return nil, err
		}
		v.Router = s.db.router
		got, err := v.Recall(q)
		if err != nil {
			return nil, err
		}
		var out [][]any
		for _, a := range got.Claims {
			out = append(out, []any{a.ID, a.Subject, a.Attribute, a.Value.V, a.Kind, round(a.Confidence), a.State, a.Source, a.Agent, a.Note, stamp(a.At)})
		}
		return out, nil
	}
	return t, s.mayRead(agent.Knowledge)
}

func (s *Session) traced(tx *engine.Tx, q aql.Trace) (record.Table, error) {
	t := record.Table{
		Name:  "what TRACE finds",
		Names: []string{"depth", "entity", "relation", "source", "target", "weight"},
		Kinds: []string{"INT", "TEXT", "TEXT", "TEXT", "TEXT", "FLOAT"},
	}
	t.Rows = func() ([][]any, error) {
		nodes, _, err := s.db.router.Trace(tx, q.From, traceOptions(q))
		var out [][]any
		for _, n := range nodes {
			out = append(out, []any{int64(n.Depth), n.EntityID, n.Via.Relation, n.Via.Src, n.Via.Dst, round(float64(n.Via.Weight))})
		}
		return out, err
	}
	return t, s.mayRead(agent.Relations)
}

func (s *Session) relations(tx *engine.Tx, _ time.Time) (record.Table, error) {
	t := record.Table{
		Name:  "relations",
		Names: []string{"source", "relation", "target", "weight"},
		Kinds: []string{"TEXT", "TEXT", "TEXT", "FLOAT"},
	}
	t.Rows = func() (out [][]any, err error) {
		err = router.Relations(tx, "", func(e router.Relation) error {
			out = append(out, []any{e.Src, e.Relation, e.Dst, round(float64(e.Weight))})
			return nil
		})
		return out, err
	}
	return t, s.mayRead(agent.Relations)
}

// ownTasks lists the tasks that this session's agent may see.
func (s *Session) ownTasks(tx *engine.Tx) ([]agent.Task, error) {
	ts, err := agent.Tasks(tx)
	var out []agent.Task
	for _, t := range ts {
		if t.Agent == "" || s.shows(t.Agent) {
			out = append(out, t)
		}
	}
	return out, err
}

func (s *Session) tasks(tx *engine.Tx, _ time.Time) (record.Table, error) {
	t := record.Table{
		Name:  "tasks",
		Names: []string{"task", "title", "agent", "state", "attempts", "priority", "start", "due", "checkpoint", "result", "changed"},
		Kinds: []string{"TEXT", "TEXT", "TEXT", "TEXT", "INT", "INT", "TIMESTAMP", "TIMESTAMP", "TEXT", "TEXT", "TIMESTAMP"},
	}
	t.Rows = func() ([][]any, error) {
		ts, err := s.ownTasks(tx)
		var out [][]any
		for _, x := range ts {
			var who any
			if x.Agent != "" {
				who = x.Agent
			}
			out = append(out, []any{x.ID, x.Title, who, x.State, int64(x.Epoch), int64(x.Priority), stamp(x.Start), stamp(x.Due), x.Checkpoint, x.Result, stamp(x.At)})
		}
		return out, err
	}
	return t, nil
}

func (s *Session) events(tx *engine.Tx, _ time.Time) (record.Table, error) {
	t := record.Table{
		Name:  "events",
		Names: []string{"task", "at", "agent", "event", "text"},
		Kinds: []string{"TEXT", "TIMESTAMP", "TEXT", "TEXT", "TEXT"},
	}
	t.Rows = func() ([][]any, error) {
		ts, err := s.ownTasks(tx)
		var out [][]any
		for _, x := range ts {
			_, es, err := agent.Events(tx, x.ID)
			if err != nil {
				return nil, err
			}
			for _, e := range es {
				out = append(out, []any{x.ID, stamp(e.At), e.Agent, e.What, e.Text})
			}
		}
		return out, err
	}
	return t, nil
}

func selectOf(collection string, where aql.Node) *aql.Query {
	return &aql.Query{Select: &aql.Select{Items: []aql.Item{{Star: true}}, From: &aql.Source{Name: collection}, Where: where}}
}
