package aurex

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/cognitive"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

func readOnly(st aql.Statement) bool {
	switch st := st.(type) {
	case aql.Recall, aql.Why, aql.Impact, aql.History, aql.Inspect, aql.Find, aql.Use, aql.Trace, aql.Path, aql.Explain, aql.Backup, aql.TaskHistory, aql.Query:
		return true
	case aql.Reconcile:
		return st.Prefer == ""
	}
	return false
}

// mayWrite applies the sandbox rule: change only branches you created.
func (s *Session) mayWrite(tx *engine.Tx, branch string) error {
	if !s.st.agent.Sandboxed {
		return nil
	}
	b, err := cognitive.GetBranch(tx, branch)
	if err != nil {
		return err
	}
	if b.Agent != s.st.agent.Name {
		return fmt.Errorf("agent %s is sandboxed and can change only branches it created, not %s; use BRANCH to make one",
			aql.Name(s.st.agent.Name), aql.Name(branch))
	}
	return nil
}

func (s *Session) notSandboxed(what string) error {
	if s.st.agent.Sandboxed {
		return fmt.Errorf("agent %s is sandboxed and cannot %s", aql.Name(s.st.agent.Name), what)
	}
	return nil
}

func (s *Session) run(tx *engine.Tx, st aql.Statement, now time.Time) (*Result, error) {
	switch st := st.(type) {
	case aql.Remember, aql.Decide, aql.Revise, aql.Confirm, aql.Validate, aql.Invalidate, aql.Embed:
		return s.write(tx, st, now)
	case aql.Reconcile:
		return s.reconcile(tx, st, now)
	case aql.Explain:
		return s.explain(tx, st, now)
	case aql.Recall, aql.Why, aql.Impact, aql.History:
		return s.read(tx, st, now)
	case aql.Inspect:
		return s.inspect(tx, st, now)
	case aql.Branch, aql.Merge, aql.Discard, aql.Use:
		return s.branching(tx, st, now)
	case aql.Register, aql.Assign, aql.Resume, aql.Checkpoint, aql.Complete, aql.StartAction, aql.EndAction,
		aql.NextTask, aql.AlterTask, aql.FailTask, aql.ReleaseTask, aql.CancelTask, aql.RetryTask, aql.TaskHistory:
		return s.agents(tx, st, now)
	case aql.CreateToken, aql.RevokeTokens, aql.LimitAgent, aql.Grant, aql.Backup, aql.PruneHistory:
		return s.access(tx, st, now)
	case aql.CreateTenant, aql.DropTenant, aql.LimitTenant, aql.DropShard:
		return s.manageTenants(tx, st, now)
	case aql.EmbedWith:
		return s.embedWith(tx, st)
	case aql.Connect, aql.Disconnect, aql.Trace, aql.Path:
		return s.graph(tx, st)
	default:
		return s.records(tx, st, now)
	}
}

func (s *Session) write(tx *engine.Tx, st aql.Statement, now time.Time) (*Result, error) {
	if err := s.mayWrite(tx, s.st.branch); err != nil {
		return nil, err
	}
	w, err := cognitive.NewWriter(tx, s.st.branch, s.st.agent.Name, now)
	if err != nil {
		return nil, err
	}
	var a *cognitive.Assessment
	verb, id := "", ""
	switch st := st.(type) {
	case aql.Remember:
		verb = "remembered"
		a, err = w.Remember(st)
	case aql.Decide:
		verb = "recorded"
		a, err = w.Decide(st)
	case aql.Revise:
		verb = "revised"
		a, err = w.Revise(st)
	case aql.Confirm:
		verb = "confirmed"
		a, err = w.Confirm(st.ID, st.Reason)
	case aql.Embed:
		verb = "embedded"
		a, err = w.Embed(st.ID, st.Embedding, s.st.agent.Sandboxed)
	case aql.Validate:
		verb = "validated"
		a, err = w.Validate(st.ID)
	case aql.Invalidate:
		verb, id = "invalidated", st.ID
		err = w.Invalidate(st.ID, st.Reason, st.Wrong)
	}
	if err != nil {
		return nil, err
	}
	var r *Result
	if a != nil {
		id = a.ID
		r = &Result{Message: verb + " " + id + ": " + a.String() + " (" + a.Kind + ", confidence " + strconv.FormatFloat(a.Confidence, 'f', 2, 64) + ")"}
		if a.State != cognitive.Active {
			r.note("%s is %s: %s", id, a.State, a.Because)
		}
	} else {
		r = say("%s %s", verb, id)
	}
	if rev, ok := st.(aql.Revise); ok && rev.Embedding == nil {
		used, err := router.HasVectors(tx)
		if err != nil {
			return nil, err
		}
		use, err := cognitive.Model(tx) // which will give it another
		if err != nil {
			return nil, err
		}
		changed, err := w.TextChanged(id)
		if err != nil {
			return nil, err
		}
		if used && changed && use == nil {
			r.note("the text changed, so NEAR cannot find %s until EMBED %s AS [...]", id, id)
		}
	}
	switch st.(type) {
	case aql.Revise, aql.Invalidate:
		steps, err := w.Impact(id)
		if err != nil {
			return nil, err
		}
		var stale []string
		for _, x := range steps[1:] {
			if x.State == cognitive.Stale {
				stale = append(stale, x.ID)
			}
		}
		if len(stale) > 0 {
			r.note("now stale: %s", strings.Join(stale, ", "))
		}
	}
	return r, nil
}

func (s *Session) reconcile(tx *engine.Tx, st aql.Reconcile, now time.Time) (*Result, error) {
	v, err := cognitive.NewView(tx, s.st.branch, now)
	if err != nil {
		return nil, err
	}
	var found []*cognitive.Assessment
	err = v.Each(st.Subject, st.Attribute, func(a *cognitive.Assessment) error {
		if a.State == cognitive.Disputed {
			found = append(found, a)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	target := aql.Name(st.Subject) + "." + aql.Name(st.Attribute)
	if len(found) == 0 {
		return nil, fmt.Errorf("nothing about %s is disputed", target)
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].Confidence > found[j].Confidence })
	if st.Prefer == "" {
		r := claimTable(found)
		if found[0].Confidence > found[1].Confidence {
			r.note("suggestion: RECONCILE %s PREFER %s (highest confidence); nothing was changed", target, found[0].ID)
		} else {
			r.note("the leading claims are equally confident, so there is no suggestion")
		}
		return r, nil
	}
	if err := s.mayWrite(tx, s.st.branch); err != nil {
		return nil, err
	}
	var keep *cognitive.Assessment
	for _, a := range found {
		if a.ID == st.Prefer {
			keep = a
		}
	}
	if keep == nil {
		return nil, fmt.Errorf("%s is not one of the disputed claims about %s", st.Prefer, target)
	}
	w, err := cognitive.NewWriter(tx, s.st.branch, s.st.agent.Name, now)
	if err != nil {
		return nil, err
	}
	reason := "reconciled in favour of " + keep.ID
	if st.Reason != "" {
		reason += ": " + st.Reason
	}
	for _, id := range keep.Conflicts {
		if err := w.Invalidate(id, reason, false); err != nil {
			return nil, err
		}
	}
	return say("kept %s and invalidated %s", keep.ID, strings.Join(keep.Conflicts, ", ")), nil
}

func claimTable(as []*cognitive.Assessment) *Result {
	r := &Result{Columns: []string{"id", "claim", "kind", "confidence", "state", "source", "evidence", "note"}}
	for _, a := range as {
		r.row(a.ID, a.String(), a.Kind, round(a.Confidence), stateText(a), a.Source, strings.Join(a.Evidence, "; "), a.Note)
	}
	r.Message = plural(len(as), "claim")
	return r
}

func stateText(a *cognitive.Assessment) string {
	if a.Because == "" {
		return a.State
	}
	return a.State + ": " + a.Because
}

func round(f float64) float64 { return float64(int(f*1000+0.5)) / 1000 }

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	if stem, ok := strings.CutSuffix(what, "ty"); ok {
		return fmt.Sprintf("%d %sties", n, stem)
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func (s *Session) read(tx *engine.Tx, st aql.Statement, now time.Time) (*Result, error) {
	v, err := cognitive.NewView(tx, s.st.branch, now)
	if err != nil {
		return nil, err
	}
	v.Router = s.db.router
	trace := func(steps []cognitive.Step) *Result {
		r := &Result{Columns: []string{"id", "claim", "kind", "confidence", "state", "source", "evidence"}}
		for _, x := range steps {
			r.row(strings.Repeat("  ", x.Depth)+x.ID, x.String(), x.Kind, round(x.Confidence), stateText(x.Assessment), x.Source, strings.Join(x.Evidence, "; "))
		}
		return r
	}
	switch st := st.(type) {
	case aql.Recall:
		start := time.Now()
		got, err := v.Recall(st)
		if err != nil {
			return nil, err
		}
		route := cognitive.Route(st)
		if got.Of > 0 {
			route = cognitive.RouteApproximate
		}
		s.db.router.Used(route, got.Read, time.Since(start))
		r := claimTable(got.Claims)
		if st.Budget > 0 {
			r.Message += fmt.Sprintf(", about %d of %d tokens", got.Tokens, st.Budget)
		}
		if got.OverBudget > 0 {
			r.note("%s left out to stay within the budget", plural(got.OverBudget, "claim"))
		}
		if got.Bare > 0 {
			r.note("%s could not be compared, having no embedding", plural(got.Bare, "claim"))
		}
		if got.Of > 0 {
			r.note("approximate: %d of %d embeddings were compared, so a claim may be missing", got.Compared, got.Of)
		}
		var states []string
		for k := range got.Hidden {
			states = append(states, k)
		}
		sort.Strings(states)
		for _, k := range states {
			r.note("%s hidden as %s; INCLUDE ALL shows everything", plural(got.Hidden[k], "claim"), k)
		}
		return r, nil
	case aql.Why:
		if v, err = v.AsOf(st.AsOf); err != nil {
			return nil, err
		}
		steps, err := v.Why(st.ID)
		if err != nil {
			return nil, err
		}
		r := &Result{Columns: trace(nil).Columns}
		for _, x := range steps {
			r.Rows = append(r.Rows, trace([]cognitive.Step{x}).Rows...)
			for _, p := range x.Records {
				state, content, err := v.RecordState(p)
				if err != nil {
					return nil, err
				}
				if tx.Allow != nil && tx.Allow(p.Collection) != nil {
					content = "not permitted"
				}
				if state == "" {
					state = "unchanged"
				}
				r.row(strings.Repeat("  ", x.Depth+1)+p.String(), content, "record", nil, state, "", "")
			}
		}
		if st.AsOf != nil && len(r.Rows) > len(steps) {
			r.note("records keep no history, so they are shown as they are now")
		}
		return r, nil
	case aql.Impact:
		var steps []cognitive.Step
		on, below := st.ID, 1 // the claim itself is the first step
		if st.Record != nil {
			ref, _, _, _, err := record.Get(tx, s.st.branch, *st.Record)
			if err != nil {
				return nil, err
			}
			on, below = ref.String(), 0
			steps, err = v.ImpactOfRecords([]aql.RecordRef{ref})
			if err != nil {
				return nil, err
			}
		} else if steps, err = v.Impact(st.ID); err != nil {
			return nil, err
		}
		r := trace(steps)
		decisions := 0
		for _, x := range steps[below:] {
			if x.Kind == cognitive.Decision {
				decisions++
			}
		}
		r.Message = fmt.Sprintf("%s on %s, including %s", rests(len(steps)-below), on, plural(decisions, "decision"))
		return r, nil
	case aql.History:
		h, err := v.History(st.ID)
		if err != nil {
			return nil, err
		}
		if len(h) == 0 {
			_, err := v.Current(st.ID)
			return nil, err
		}
		r := &Result{Columns: []string{"at", "branch", "agent", "change", "claim", "confidence", "reason"}}
		for _, x := range h {
			r.row(x.At.Format(time.RFC3339), x.Branch, x.Agent, x.Op, x.String(), round(x.Conf), x.Reason)
		}
		if from, err := cognitive.Pruned(tx); err != nil {
			return nil, err
		} else if from != nil && h[0].At.Before(*from) {
			r.note("versions replaced before %s may be missing, since history was pruned", from.Format(time.RFC3339))
		}
		return r, nil
	}
	return nil, fmt.Errorf("unhandled statement %T", st)
}

func rests(n int) string {
	if n == 1 {
		return "1 claim rests"
	}
	return fmt.Sprintf("%d claims rest", n)
}

func (s *Session) inspect(tx *engine.Tx, st aql.Inspect, now time.Time) (*Result, error) {
	v, err := cognitive.NewView(tx, s.st.branch, now)
	if err != nil {
		return nil, err
	}
	r := &Result{}
	switch st.What {
	case "AGENTS":
		as, err := agent.List(tx)
		if err != nil {
			return nil, err
		}
		tokens, err := agent.CountTokens(tx)
		if err != nil {
			return nil, err
		}
		r.Columns = []string{"agent", "sandboxed", "trust", "tokens", "limits", "permissions"}
		for _, a := range as {
			if !s.shows(a.Name) {
				continue
			}
			used, err := agent.Space(tx, a.Name)
			if err != nil {
				return nil, err
			}
			t, _, _, err := v.Trust(cognitive.AgentSource(a.Name))
			if err != nil {
				return nil, err
			}
			r.row(a.Name, a.Sandboxed, round(t), tokens[a.Name], a.Describe(used), a.Permissions())
		}
	case "BRANCHES":
		bs, err := cognitive.Branches(tx)
		if err != nil {
			return nil, err
		}
		r.Columns = []string{"branch", "parent", "state", "created by", "created"}
		for _, b := range bs {
			r.row(b.Name, b.Parent, b.State, b.Agent, b.At.Format(time.RFC3339))
		}
	case "TASKS":
		ts, err := agent.Tasks(tx)
		if err != nil {
			return nil, err
		}
		r.Columns = []string{"task", "title", "agent", "state", "times resumed", "checkpoint", "result", "priority", "due", "waiting for"}
		for _, t := range ts {
			if t.Agent != "" && !s.shows(t.Agent) {
				continue
			}
			waits, _, err := t.Waits(tx, now)
			if err != nil {
				return nil, err
			}
			who := t.Agent
			if who == "" {
				who = "ANYONE"
			}
			r.row(t.ID, t.Title, who, t.State, t.Epoch, t.Checkpoint, t.Result, t.Priority, when(t.Due), waits)
		}
	case "ACTIONS":
		as, err := agent.Actions(tx, st.Name)
		if err != nil {
			return nil, err
		}
		if as, err = s.ownActions(tx, as); err != nil {
			return nil, err
		}
		r.Columns = []string{"task", "action", "state", "attempts", "result", "at", "key"}
		for _, a := range as {
			r.row(a.Task, a.Name, a.State, a.Attempts, a.Text, a.At.Format(time.RFC3339), a.Key)
		}
		r.Message = plural(len(as), "action")
	case "MODEL":
		return s.inspectModel(tx)
	case "ROUTER":
		r.Columns = []string{"route", "times used", "read in full", "average ms"}
		for _, x := range s.db.router.Routes() {
			r.row(x.Name, x.Uses, x.Items, round(float64(x.Time.Microseconds())/1000/float64(x.Uses)))
		}
		relations, embeddings, bytes := s.db.router.Memory()
		r.Message = fmt.Sprintf("in memory: %s, %s (%.1f MB)", plural(relations, "relation"), plural(embeddings, "embedding"), float64(bytes)/(1<<20))
		r.note("counted since the database was opened; FIND chooses its own route, which EXPLAIN shows")
	case "CONFLICTS", "DECISIONS":
		var as []*cognitive.Assessment
		err := v.Each("", "", func(a *cognitive.Assessment) error {
			if st.What == "CONFLICTS" && a.State == cognitive.Disputed || st.What == "DECISIONS" && a.Kind == cognitive.Decision {
				as = append(as, a)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return claimTable(as), nil
	case "SOURCES":
		ss, err := v.Sources()
		if err != nil {
			return nil, err
		}
		r.Columns = []string{"source", "claims", "confirmed", "wrong", "trust"}
		for _, x := range ss {
			r.row(x.Name, x.Claims, x.Right, x.Wrong, round(x.Trust))
		}
	case "COLLECTIONS":
		cs, err := record.List(tx)
		if err != nil {
			return nil, err
		}
		r.Columns = []string{"collection", "fields", "indexes"}
		for _, c := range cs {
			if a := s.rules(); a.Restricted && a.Rights[agent.On(c.Name)] == (agent.Right{}) {
				continue
			}
			var fs []string
			for _, f := range c.Fields {
				t := aql.Name(f.Name) + ": " + f.TypeName()
				if f.PrimaryKey && c.Key == nil {
					t += " PRIMARY KEY"
				}
				if f.NotNull {
					t += " NOT NULL"
				}
				if f.Default != "" {
					t += " DEFAULT " + f.Default
				}
				if f.References != "" {
					t += " REFERENCES " + aql.Name(f.References)
					if f.OnRemove != "" {
						t += " ON REMOVE " + f.OnRemove
					}
				}
				fs = append(fs, t)
			}
			if c.Key != nil {
				var on []string
				for _, k := range c.Key {
					on = append(on, aql.Name(k))
				}
				fs = append(fs, "PRIMARY KEY ("+strings.Join(on, ", ")+")")
			}
			for _, x := range c.Checks {
				fs = append(fs, "CHECK ("+x+")")
			}
			var xs []string
			for _, x := range c.Indexes {
				if x.Reference {
					continue // implied by the field
				}
				var on []string
				for _, f := range x.Fields {
					on = append(on, aql.Name(f))
				}
				t := aql.Name(x.Name) + " (" + strings.Join(on, ", ") + ")"
				if x.Unique {
					t = "UNIQUE " + t
				}
				xs = append(xs, t)
			}
			r.row(c.Name, strings.Join(fs, ", "), strings.Join(xs, ", "))
		}
	case "VIEWS":
		vs, err := record.Views(tx)
		if err != nil {
			return nil, err
		}
		r.Columns = []string{"view", "query"}
		for _, v := range vs {
			r.row(v[0], v[1])
		}
	case "TRIGGERS":
		cs, err := record.List(tx)
		if err != nil {
			return nil, err
		}
		r.Columns = []string{"trigger", "collection", "runs"}
		for _, c := range cs {
			if a := s.rules(); a.Restricted && a.Rights[agent.On(c.Name)] == (agent.Right{}) {
				continue
			}
			for _, x := range c.Triggers {
				r.row(x.Name, c.Name, x.Text(c.Name))
			}
		}
	case "ADVICE":
		return s.db.advice.list(tx)
	case "COPIES":
		return s.inspectCopies()
	case "GRAPH":
		return s.inspectGraph(tx)
	case "ENTITIES":
		return s.inspectEntities(tx)
	case "DATABASE":
		if s.db.of != nil { // the files are not its own
			return say("records and indexes are intact"), record.Check(tx)
		}
		c, err := tx.Check()
		if err != nil {
			return nil, err
		}
		if err := record.Check(tx); err != nil {
			return nil, err
		}
		if err := checkTenants(tx); err != nil {
			return nil, err
		}
		return say("storage is intact: %d pages, %d free", c.Pages, c.FreePages), nil
	case "SHARDS":
		return s.inspectShards(tx)
	case "TENANTS":
		return s.inspectTenants(tx)
	case "MERGE":
		as, records, cs, err := cognitive.PreviewMerge(tx, st.Name, now)
		if err != nil {
			return nil, err
		}
		r = claimTable(as)
		for _, c := range records {
			r.row(c.Ref.String(), c.Text, "record", nil, c.What, "", "", "")
		}
		if len(records) > 0 {
			r.Message += " and " + plural(len(records), "record")
		}
		r.Message += " would be merged"
		for _, c := range cs {
			r.note("%s conflict: %s", c.Kind, c.Text)
		}
	}
	return r, nil
}

func (s *Session) branching(tx *engine.Tx, st aql.Statement, now time.Time) (*Result, error) {
	switch st := st.(type) {
	case aql.Branch:
		from := st.From
		if from == "" {
			from = s.st.branch
		}
		if err := cognitive.CreateBranch(tx, st.Name, from, s.st.agent.Name, now); err != nil {
			return nil, err
		}
		s.st.branch = st.Name
		return say("created branch %s from %s and switched to it", aql.Name(st.Name), aql.Name(from)), nil
	case aql.Use:
		if st.What == "AGENT" {
			if s.locked && st.Name != s.st.agent.Name {
				return nil, fmt.Errorf("this session is locked to agent %s", aql.Name(s.st.agent.Name))
			}
			a, err := agent.Get(tx, st.Name)
			if err != nil {
				return nil, err
			}
			s.st.agent = a
			return say("acting as %s", aql.Name(a.Name)), nil
		}
		b, err := cognitive.GetBranch(tx, st.Name)
		if err != nil {
			return nil, err
		}
		s.st.branch = b.Name
		r := say("on branch %s", aql.Name(b.Name))
		if b.State != cognitive.Open {
			r.note("this branch is %s, so it can only be read", b.State)
		}
		return r, nil
	case aql.Discard:
		if err := s.mayWrite(tx, st.Name); err != nil {
			return nil, err
		}
		if s.rules().Restricted {
			if b, err := cognitive.GetBranch(tx, st.Name); err != nil {
				return nil, err
			} else if b.Agent != s.st.agent.Name {
				return nil, fmt.Errorf("agent %s has no permission to discard a branch that it did not create", aql.Name(s.st.agent.Name))
			}
		}
		parent, err := cognitive.DiscardBranch(tx, st.Name)
		if err != nil {
			return nil, err
		}
		if s.st.branch == st.Name {
			s.st.branch = parent
		}
		return say("discarded branch %s; now on %s", aql.Name(st.Name), aql.Name(s.st.branch)), nil
	case aql.Merge:
		b, err := cognitive.GetBranch(tx, st.Name)
		if err != nil {
			return nil, err
		}
		for _, n := range []string{b.Name, b.Parent} {
			if n == "" {
				continue
			}
			if err := s.mayWrite(tx, n); err != nil {
				return nil, err
			}
		}
		m, err := cognitive.MergeBranch(tx, st.Name, st.Prefer, s.st.agent.Name, now)
		if err != nil {
			return nil, err
		}
		if s.st.branch == st.Name {
			s.st.branch = m.Into
		}
		what := plural(len(m.Merged), "claim")
		if len(m.Records) > 0 {
			what += " and " + plural(len(m.Records), "record")
		}
		r := say("merged %s from %s into %s; now on %s", what, aql.Name(st.Name), aql.Name(m.Into), aql.Name(s.st.branch))
		if len(m.Skipped) > 0 {
			r.note("dropped from the branch: %s", strings.Join(m.Skipped, ", "))
		}
		if len(m.Superseded) > 0 {
			r.note("invalidated on %s: %s", aql.Name(m.Into), strings.Join(m.Superseded, ", "))
		}
		if m.Dropped > 0 {
			r.note("kept what %s has where both changed the same thing, in %s", aql.Name(m.Into), plural(m.Dropped, "record"))
		}
		if len(m.Records) > 0 && s.st.branch == m.Into {
			return r, s.noteStale(tx, r, m.Records, now)
		}
		return r, nil
	}
	return nil, fmt.Errorf("unhandled statement %T", st)
}

func (s *Session) agents(tx *engine.Tx, st aql.Statement, now time.Time) (*Result, error) {
	me := s.st.agent.Name
	switch st := st.(type) {
	case aql.Register:
		if err := s.notSandboxed("register agents"); err != nil {
			return nil, err
		}
		if err := agent.Register(tx, st.Name, st.Sandboxed, now); err != nil {
			return nil, err
		}
		return say("registered agent %s", aql.Name(st.Name)), nil
	case aql.Assign:
		if err := s.notSandboxed("assign tasks"); err != nil {
			return nil, err
		}
		if agent.Planned(st) {
			if err := s.queue(tx); err != nil {
				return nil, err
			}
		}
		t, err := agent.Assign(tx, st, me, now)
		if err != nil {
			return nil, err
		}
		if t.Pool {
			return say("added %s for anyone to take", t.ID), nil
		}
		return say("assigned %s to %s", t.ID, aql.Name(t.Agent)), nil
	case aql.AlterTask, aql.CancelTask, aql.RetryTask:
		return s.manageTask(tx, st, now)
	case aql.NextTask:
		if err := s.queue(tx); err != nil {
			return nil, err
		}
		t, soon, err := agent.Next(tx, me, now)
		if err != nil {
			return nil, err
		}
		if t == nil {
			r := &Result{Message: "no task is ready", Columns: taskColumns}
			if !soon.IsZero() {
				r.note("the next will be at %s", soon.Format(time.RFC3339))
			}
			return r, nil
		}
		return s.took(tx, t, "took")
	case aql.Resume:
		t, err := agent.Resume(tx, st.Task, me, now)
		if err != nil {
			return nil, err
		}
		r, err := s.took(tx, &t, "resumed")
		if err != nil {
			return nil, err
		}
		r.Columns, r.Rows = []string{"checkpoint"}, nil
		if t.Checkpoint != "" {
			r.row(t.Checkpoint)
		}
		return r, nil
	case aql.FailTask:
		if err := s.queue(tx); err != nil {
			return nil, err
		}
		t, again, err := agent.Fail(tx, st.Task, me, s.st.epochs[st.Task], st.Reason, now)
		if err != nil {
			return nil, err
		}
		if t.State == agent.Gone {
			return repeats(say("%s failed for good, after %s", t.ID, plural(t.Failures, "failure")), again), nil
		}
		return say("%s failed and can be tried again from %s", t.ID, t.Start.Format(time.RFC3339)), nil
	case aql.ReleaseTask:
		if err := s.queue(tx); err != nil {
			return nil, err
		}
		return say("released %s", st.Task), agent.Release(tx, st.Task, me, s.st.epochs[st.Task], now)
	case aql.TaskHistory:
		t, es, err := agent.Events(tx, st.Task)
		if err != nil {
			return nil, err
		}
		if t.Agent != "" && !s.shows(t.Agent) {
			return nil, fmt.Errorf("agent %s has no permission to see the tasks of others", aql.Name(me))
		}
		r := &Result{Columns: []string{"at", "agent", "event", "text"}, Message: plural(len(es), "event")}
		for _, e := range es {
			r.row(e.At.Format(time.RFC3339Nano), e.Agent, e.What, e.Text)
		}
		return r, nil
	case aql.StartAction:
		if s.tx != nil {
			return nil, errors.New("START ACTION must be saved before you act, so it cannot be used inside BEGIN")
		}
		a, perform, err := agent.StartAction(tx, st, me, s.st.epochs[st.Task], now)
		if err != nil {
			return nil, err
		}
		r := &Result{Columns: []string{"perform", "state", "result", "attempts", "key"}}
		r.row(perform, a.State, a.Text, a.Attempts, a.Key)
		switch {
		case perform:
			r.Message = "do it now, then FINISH ACTION or FAIL ACTION"
		case a.State == agent.Finished:
			r.Message = "already done, so do not repeat it"
		default:
			r.Message = "do not repeat it yet: it was started before, and may or may not have happened"
			r.note("if you find that it happened, FINISH ACTION; if not, or if repeating is harmless, START ACTION ... AGAIN")
		}
		return r, nil
	case aql.EndAction:
		if err := agent.EndAction(tx, st, me, s.st.epochs[st.Task], now); err != nil {
			return nil, err
		}
		if st.Failed {
			return say("recorded that %s did not happen; it can be started again", aql.Quote(st.Name)), nil
		}
		return say("finished %s", aql.Quote(st.Name)), nil
	case aql.Checkpoint:
		if err := agent.Checkpoint(tx, st.Task, me, s.st.epochs[st.Task], st.State, now); err != nil {
			return nil, err
		}
		return say("saved checkpoint for %s", st.Task), nil
	case aql.Complete:
		again, err := agent.Complete(tx, st.Task, me, s.st.epochs[st.Task], st.Result, now)
		if err != nil {
			return nil, err
		}
		r := repeats(say("completed %s", st.Task), again)
		open, err := agent.Unfinished(tx, st.Task)
		if len(open) > 0 {
			r.note("it is not known whether these happened: %s", strings.Join(open, ", "))
		}
		return r, err
	}
	return nil, fmt.Errorf("unhandled statement %T", st)
}

func (s *Session) records(tx *engine.Tx, st aql.Statement, now time.Time) (*Result, error) {
	if q, ok := st.(aql.Find); ok {
		fields, rows, err := record.Find(tx, s.st.branch, q)
		if err != nil {
			return nil, err
		}
		return &Result{Columns: fields, Rows: rows, Message: plural(len(rows), "record")}, nil
	}
	if q, ok := st.(aql.Query); ok {
		fields, rows, err := record.RunQuery(s.env(tx, now), &q)
		if err != nil {
			return nil, err
		}
		return &Result{Columns: fields, Rows: rows, Message: plural(len(rows), "record")}, nil
	}
	switch st.(type) {
	case aql.Insert, aql.Update, aql.Remove, aql.InsertQuery, aql.UpdateQuery, aql.RemoveQuery:
		if err := s.mayWrite(tx, s.st.branch); err != nil {
			return nil, err
		}
	default:
		if err := s.notSandboxed("change collections"); err != nil {
			return nil, err
		}
		if s.st.branch != cognitive.Main {
			return nil, errors.New("branches share the definitions of collections and indexes, so those can be changed only from main; USE BRANCH main first")
		}
	}
	switch st := st.(type) {
	case aql.CreateCollection:
		if st.IfMissing {
			if ok, err := record.Exists(tx, st.Name); err != nil || ok {
				return say("collection %s already exists and was left as it is", aql.Name(st.Name)), err
			}
		}
		s.relimit = true // for CHECK and DEFAULT, which an earlier AUREX would ignore
		return say("created collection %s", aql.Name(st.Name)), record.Create(tx, st)
	case aql.CreateView:
		s.relimit = true
		return say("created view %s", aql.Name(st.Name)), record.CreateView(s.env(tx, now), st)
	case aql.DropView:
		if ok, err := record.DropView(tx, st); err != nil || !ok {
			return say("there is no view %s", aql.Name(st.Name)), err
		}
		return say("dropped view %s", aql.Name(st.Name)), nil
	case aql.CreateTrigger:
		s.relimit = true
		return say("created trigger %s on %s", aql.Name(st.Name), aql.Name(st.Collection)), record.CreateTrigger(tx, st)
	case aql.DropTrigger:
		if ok, err := record.DropTrigger(tx, st); err != nil || !ok {
			return say("there is no trigger %s", aql.Name(st.Name)), err
		}
		return say("dropped trigger %s", aql.Name(st.Name)), nil
	case aql.DropCollection:
		if st.IfExists {
			if ok, err := record.Exists(tx, st.Name); err != nil || !ok {
				return say("there is no collection %s", aql.Name(st.Name)), err
			}
		}
		// A later collection of the same name is another one.
		if err := agent.Forget(tx, st.Name); err != nil {
			return nil, err
		}
		s.relimit = true
		return say("dropped collection %s", aql.Name(st.Name)), record.Drop(tx, st.Name)
	case aql.AlterCollection:
		refs, err := record.Alter(tx, st)
		if err != nil {
			return nil, err
		}
		s.relimit = s.relimit || st.Field.Default != ""
		what := map[string]string{"ADD": "added field %s to %s", "RENAME": "renamed field %s in %s", "DROP": "dropped field %s from %s"}[st.What]
		r := say(what, aql.Name(st.Field.Name), aql.Name(st.Collection))
		return r, s.noteStale(tx, r, refs, now)
	case aql.CreateIndex:
		return say("created index %s on %s", aql.Name(st.Name), aql.Name(st.Collection)), record.CreateIndex(tx, st)
	case aql.DropIndex:
		return say("dropped index %s on %s", aql.Name(st.Name), aql.Name(st.Collection)), record.DropIndex(tx, st)
	case aql.Insert:
		n, err := record.Insert(tx, s.st.branch, st)
		return s.inserted(tx, n, err, now)
	case aql.Update:
		refs, err := record.Update(tx, s.st.branch, st)
		if err != nil {
			return nil, err
		}
		r := say("updated %s", plural(len(refs), "record"))
		return r, s.noteStale(tx, r, refs, now)
	case aql.InsertQuery:
		n, err := record.InsertQuery(s.env(tx, now), st)
		return s.inserted(tx, n, err, now)
	case aql.UpdateQuery:
		refs, err := record.UpdateQuery(s.env(tx, now), st)
		if err != nil {
			return nil, err
		}
		r := say("updated %s", plural(len(refs), "record"))
		return r, s.noteStale(tx, r, refs, now)
	case aql.Remove, aql.RemoveQuery:
		var x *record.Removed
		var err error
		if q, ok := st.(aql.RemoveQuery); ok {
			x, err = record.RemoveQuery(s.env(tx, now), q)
		} else {
			x, err = record.Remove(tx, s.st.branch, st.(aql.Remove))
		}
		if err != nil {
			return nil, err
		}
		r := say("removed %s", plural(x.Matched, "record"))
		if x.Cascaded > 0 {
			r.note("also removed %s that referred to them", plural(x.Cascaded, "record"))
		}
		if x.Cleared > 0 {
			r.note("cleared the reference in %s", plural(x.Cleared, "record"))
		}
		return r, s.noteStale(tx, r, x.Changed, now)
	}
	return nil, fmt.Errorf("unhandled statement %T", st)
}

// inserted reports new records, and what became of others through triggers.
func (s *Session) inserted(tx *engine.Tx, n int, err error, now time.Time) (*Result, error) {
	r := say("inserted %s", plural(n, "record"))
	if err != nil {
		return r, err
	}
	return r, s.noteStale(tx, r, nil, now)
}
