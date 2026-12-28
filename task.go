package aurex

import (
	"fmt"
	"strings"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
)

var taskColumns = []string{"task", "title", "attempt", "checkpoint", "due", "results before"}

func when(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// queue prepares the database for planned tasks, which an earlier AUREX must then not open.
func (s *Session) queue(tx *engine.Tx) error {
	fresh, err := agent.Queue(tx)
	s.relimit = s.relimit || fresh
	return err
}

func repeats(r *Result, again string) *Result {
	if again != "" {
		r.note("%s will repeat it", again)
	}
	return r
}

// took notes that this session is now doing a task, and says what it needs to know.
func (s *Session) took(tx *engine.Tx, t *agent.Task, verb string) (*Result, error) {
	s.st.epochs[t.ID] = t.Epoch
	before, err := t.Results(tx)
	if err != nil {
		return nil, err
	}
	r := &Result{Message: fmt.Sprintf("%s %s (attempt %d): %s", verb, t.ID, t.Epoch, t.Title), Columns: taskColumns}
	r.row(t.ID, t.Title, t.Epoch, t.Checkpoint, when(t.Due), strings.Join(before, "; "))
	if t.Checkpoint == "" {
		r.note("there is no checkpoint yet, so start from the beginning")
	}
	if t.Lease > 0 {
		r.note("CHECKPOINT %s at least every %s, or others may take it", t.ID, t.Lease)
	}
	open, err := agent.Unfinished(tx, t.ID)
	if len(open) > 0 {
		r.note("started before and not finished, so find out whether they happened: %s", strings.Join(open, ", "))
	}
	return r, err
}

// manageTask changes tasks whoever they belong to.
func (s *Session) manageTask(tx *engine.Tx, st aql.Statement, now time.Time) (*Result, error) {
	if err := s.notSandboxed("change tasks"); err != nil {
		return nil, err
	}
	if err := s.queue(tx); err != nil {
		return nil, err
	}
	me := s.st.agent.Name
	switch st := st.(type) {
	case aql.AlterTask:
		t, err := agent.Alter(tx, st, me, now)
		return say("changed %s", t.ID), err
	case aql.CancelTask:
		return say("cancelled %s", st.Task), agent.Cancel(tx, st.Task, me, st.Reason, now)
	case aql.RetryTask:
		return say("%s can be taken again", st.Task), agent.Retry(tx, st.Task, me, now)
	}
	return nil, fmt.Errorf("unhandled statement %T", st)
}
