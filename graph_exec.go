package aurex

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/index/graph"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

func (s *Session) graph(tx *engine.Tx, st aql.Statement) (*Result, error) {
	switch st := st.(type) {
	case aql.Connect:
		if err := s.notSandboxed("modify graph relations"); err != nil {
			return nil, err
		}
		w := float32(st.Weight)
		if w == 0 {
			w = 1.0
		}
		e := router.Relation{
			Src:      st.Src,
			Dst:      st.Dst,
			Relation: st.Relation,
			Weight:   w,
			Props:    st.Props,
		}
		if err := router.Connect(tx, e); err != nil {
			return nil, err
		}
		return say("connected %s -[%s]-> %s (weight %.2f)", aql.Name(st.Src), aql.Name(st.Relation), aql.Name(st.Dst), w), nil

	case aql.Disconnect:
		if err := s.notSandboxed("modify graph relations"); err != nil {
			return nil, err
		}
		if err := router.Disconnect(tx, st.Src, st.Dst, st.Relation); errors.Is(err, engine.ErrNotFound) {
			return nil, fmt.Errorf("relation %s -[%s]-> %s does not exist", aql.Name(st.Src), aql.Name(st.Relation), aql.Name(st.Dst))
		} else if err != nil {
			return nil, err
		}
		return say("disconnected %s -[%s]-> %s", aql.Name(st.Src), aql.Name(st.Relation), aql.Name(st.Dst)), nil

	case aql.Trace:
		nodes, _, err := s.db.router.Trace(tx, st.From, traceOptions(st))
		if err != nil {
			return nil, err
		}
		r := &Result{
			Columns: []string{"depth", "entity", "relation", "from", "to", "weight"},
			Message: plural(len(nodes), "entity"),
		}
		for _, n := range nodes {
			r.row(n.Depth, n.EntityID, n.Via.Relation, n.Via.Src, n.Via.Dst, round(float64(n.Via.Weight)))
		}
		return r, nil

	case aql.Path:
		edges, _, err := s.db.router.Path(tx, st.From, st.To, st.Relations...)
		if err != nil {
			return nil, err
		}
		r := &Result{
			Columns: []string{"hop", "src", "relation", "dst", "weight"},
		}
		if len(edges) == 0 {
			r.Message = fmt.Sprintf("no path from %s to %s", aql.Name(st.From), aql.Name(st.To))
			return r, nil
		}
		r.Message = plural(len(edges), "hop")
		for i, e := range edges {
			r.row(i+1, e.Src, e.Relation, e.Dst, round(float64(e.Weight)))
		}
		return r, nil
	}
	return nil, fmt.Errorf("unhandled graph statement %T", st)
}

func traceOptions(st aql.Trace) graph.TraceOptions {
	dir := graph.Outgoing
	switch st.Direction {
	case "INCOMING":
		dir = graph.Incoming
	case "BOTH":
		dir = graph.Both
	}
	return graph.TraceOptions{MaxDepth: st.Depth, Direction: dir, Relations: st.Relations, MinWeight: float32(st.MinWeight), Limit: st.Limit}
}

// explainGraph shows the route a TRACE or PATH takes.
func (s *Session) explainGraph(tx *engine.Tx, st aql.Statement, analyze bool) (*record.Explanation, error) {
	t, trace := st.(aql.Trace)
	how, err := s.db.router.PlanGraph(tx, trace && traceOptions(t).Direction == graph.Outgoing)
	if err != nil {
		return nil, err
	}
	n, start := 0, time.Now()
	if analyze {
		if trace {
			var nodes []graph.TraceNode
			nodes, how, err = s.db.router.Trace(tx, t.From, traceOptions(t))
			n = len(nodes)
		} else {
			p := st.(aql.Path)
			var path []graph.Edge
			path, how, err = s.db.router.Path(tx, p.From, p.To, p.Relations...)
			n = len(path)
		}
	}
	return &record.Explanation{Ran: analyze, Steps: []record.Step{{What: how, Estimate: -1, Actual: n, Time: time.Since(start)}}}, err
}

func (s *Session) inspectGraph(tx *engine.Tx) (*Result, error) {
	counts := map[string]int{}
	total := 0
	err := kv.Scan[router.Relation](tx, kv.Edges, "", func(_ string, e router.Relation) error {
		counts[e.Relation]++
		total++
		return nil
	})
	if err != nil {
		return nil, err
	}
	rels := make([]string, 0, len(counts))
	for k := range counts {
		rels = append(rels, k)
	}
	sort.Strings(rels)
	r := &Result{
		Columns: []string{"relation", "edges"},
		Message: plural(total, "edge"),
	}
	for _, rel := range rels {
		r.row(rel, counts[rel])
	}
	return r, nil
}

const maxEntities = 1000

// inspectEntities lists what relations connect, so that there is somewhere to start.
func (s *Session) inspectEntities(tx *engine.Tx) (*Result, error) {
	type degree struct{ out, in int }
	found := map[string]degree{}
	err := kv.Scan[router.Relation](tx, kv.Edges, "", func(_ string, e router.Relation) error {
		d := found[e.Src]
		d.out++
		found[e.Src] = d
		d = found[e.Dst]
		d.in++
		found[e.Dst] = d
		return nil
	})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(found))
	for k := range found {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := found[names[i]], found[names[j]]
		if a.out+a.in != b.out+b.in {
			return a.out+a.in > b.out+b.in
		}
		return names[i] < names[j]
	})
	r := &Result{Columns: []string{"entity", "outgoing", "incoming"}, Message: plural(len(names), "entity")}
	if len(names) > maxEntities {
		names = names[:maxEntities]
		r.note("only the %d most connected are shown", maxEntities)
	}
	for _, k := range names {
		r.row(k, found[k].out, found[k].in)
	}
	return r, nil
}
