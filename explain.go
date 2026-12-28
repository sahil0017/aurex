package aurex

import (
	"fmt"
	"strings"
	"time"

	"github.com/sahil0017/aurex/cognitive"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

// noteStale reports claims that no longer hold because records changed.
func (s *Session) noteStale(tx *engine.Tx, r *Result, refs []aql.RecordRef, now time.Time) error {
	if also := record.Touched(tx); also != nil {
		refs = append(refs[:len(refs):len(refs)], also...)
	}
	if len(refs) == 0 {
		return nil
	}
	v, err := cognitive.NewView(tx, s.st.branch, now)
	if err != nil {
		return err
	}
	steps, err := v.ImpactOfRecords(refs)
	if err != nil {
		return err
	}
	const most = 20
	var ids []string
	for _, x := range steps {
		if x.State == cognitive.Stale {
			ids = append(ids, x.ID)
		}
	}
	if n := len(ids); n > most {
		ids = append(ids[:most], fmt.Sprintf("and %d more", n-most))
	}
	if len(ids) > 0 {
		r.note("now stale: %s", strings.Join(ids, ", "))
	}
	return nil
}

func (s *Session) explain(tx *engine.Tx, st aql.Explain, now time.Time) (*Result, error) {
	var x *record.Explanation
	var err error
	switch q := st.Statement.(type) {
	case aql.Find:
		x, err = record.ExplainFind(tx, s.st.branch, q, st.Analyze)
	case aql.Query:
		x, err = record.ExplainQuery(s.env(tx, now), &q, st.Analyze)
	case aql.UpdateQuery:
		x, err = record.ExplainQuery(s.env(tx, now), selectOf(q.Collection, q.Where), false)
	case aql.RemoveQuery:
		x, err = record.ExplainQuery(s.env(tx, now), selectOf(q.Collection, q.Where), false)
	case aql.Update:
		x, err = record.ExplainChange(tx, s.st.branch, q.Collection, q.Where)
	case aql.Remove:
		x, err = record.ExplainChange(tx, s.st.branch, q.Collection, q.Where)
	case aql.Recall:
		x, err = s.explainRecall(tx, q, st.Analyze, now)
	case aql.Trace, aql.Path:
		x, err = s.explainGraph(tx, q, st.Analyze)
	default:
		return nil, fmt.Errorf("cannot explain %T", q)
	}
	if err != nil {
		return nil, err
	}
	r := &Result{Columns: []string{"step", "estimated"}}
	if x.Ran {
		r.Columns = append(r.Columns, "actual", "ms")
	}
	for i, p := range x.Steps {
		var est any
		if p.Estimate >= 0 {
			est = p.Estimated()
		}
		row := []any{fmt.Sprintf("%d. %s", i+1, p.What), est}
		if x.Ran {
			row = append(row, p.Actual, fmt.Sprintf("%.3f", float64(p.Time.Microseconds())/1000))
		}
		r.Rows = append(r.Rows, row)
	}
	if x.Advice != "" {
		r.note("this reads every record; an index may help: %s", x.Advice)
	}
	return r, nil
}

func (s *Session) explainRecall(tx *engine.Tx, q aql.Recall, analyze bool, now time.Time) (*record.Explanation, error) {
	v, err := cognitive.NewView(tx, s.st.branch, now)
	if err != nil {
		return nil, err
	}
	v.Router = s.db.router
	how, n, err := v.Reach(q)
	if err != nil {
		return nil, err
	}
	got := &cognitive.Recalled{}
	if analyze {
		if got, err = v.Recall(q); err != nil {
			return nil, err
		}
	}
	x := &record.Explanation{Ran: analyze}
	add := func(what string, estimate, actual int, t time.Duration) {
		x.Steps = append(x.Steps, record.Step{What: what, Estimate: estimate, Actual: actual, Time: t})
	}
	near := q.Near != nil || q.NearClaim != ""
	grouped := got.Of > 0
	if grouped {
		add("look in the groups of embeddings most like it", got.Of, got.Compared, 0)
		how, n = "check the headers of the claims most alike", -1
	} else if near && q.Approximate && q.Subject == "" && !analyze {
		how += fmt.Sprintf(", or with %d embeddings or more, look in the groups most like it", s.db.router.GroupFrom)
	}
	add(how, n, got.Listed, got.Sifting)
	var keep []string
	if q.Where != nil {
		keep = append(keep, "meet "+q.Where.String())
	}
	if q.RequireEvidence {
		keep = append(keep, "have evidence")
	}
	if keep != nil {
		add("rule out by header those that cannot "+strings.Join(keep, " and "), -1, got.Possible, 0)
	}
	if near && !grouped {
		where := "in memory"
		if got.Loaded > 0 {
			where = fmt.Sprintf("after reading %d from the store", got.Loaded)
		} else if !analyze {
			where = "exactly"
		}
		add("compare embeddings "+where, -1, got.Compared, 0)
	}
	if near && q.Limit <= 0 && q.Budget <= 0 {
		q.Limit = cognitive.NearLimit
	}
	read := "read claims, best first"
	switch {
	case q.Limit > 0:
		read += fmt.Sprintf(", until %d are certain", q.Limit)
	case q.Budget > 0:
		read += fmt.Sprintf(", while they fit in %d tokens", q.Budget)
	}
	add(read+", and judge each from what it rests on", -1, got.Read, got.Reading)
	last := "rank by confidence"
	if q.Matching != "" || near {
		last += " and relevance"
	}
	if q.Limit > 0 && q.Budget > 0 {
		last += fmt.Sprintf(", fill %d tokens", q.Budget)
	}
	add(last, -1, len(got.Claims), 0)
	return x, nil
}
