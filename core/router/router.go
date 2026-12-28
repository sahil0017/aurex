// Package router decides how each query reaches its data, and keeps the in-memory
// structures that make some routes fast.
//
// All data lives in one place, the transactional store. What the router keeps in
// memory is a disposable copy: it is checked against the transaction that is
// reading, is brought up to date or bypassed if it does not match, and is rebuilt
// after a restart. A route can therefore change how long an answer takes but never
// the answer, and no write has to reach two places.
package router

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/index/graph"
	"github.com/sahil0017/aurex/internal/kv"
)

// Router is safe for concurrent use. Methods that take a transaction see exactly
// what that transaction sees, including its own changes.
type Router struct {
	mu           sync.Mutex
	graph        *graph.Index // never changed once here
	graphVersion uint64
	fill         sync.Mutex // held while reading embeddings into memory
	vectors      *vectors
	room         *room // for embeddings
	routes       map[string]*Route
}

// New returns a router that keeps at most this many bytes of embeddings in memory.
// The rest are read from the store each time.
func New(vectorBytes int) *Router {
	return with(&room{limit: int64(vectorBytes)})
}

// Another returns a router for other data that shares this one's limit on memory.
func (r *Router) Another() *Router {
	return with(r.room)
}

func with(r *room) *Router {
	return &Router{room: r, vectors: newVectors(r, 0), routes: map[string]*Route{}}
}

// Release gives up the memory for embeddings, once the data is gone.
func (r *Router) Release() {
	r.fill.Lock()
	defer r.fill.Unlock()
	r.room.used.Add(-int64(r.vectors.bytes))
	r.vectors = newVectors(&room{}, r.vectors.made)
}

// Route is how often a way of reaching data was chosen and what it cost.
type Route struct {
	Name  string
	Uses  int
	Items int // claims or relations read in full
	Time  time.Duration
}

// Used records that a query took a route.
func (r *Router) Used(name string, items int, t time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	x := r.routes[name]
	if x == nil {
		x = &Route{Name: name}
		r.routes[name] = x
	}
	x.Uses++
	x.Items += items
	x.Time += t
}

// Routes lists the routes used since the database was opened, by name.
func (r *Router) Routes() []Route {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Route
	for _, x := range r.routes {
		out = append(out, *x)
	}
	slices.SortFunc(out, func(a, b Route) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Relation is a stored edge of the graph.
type Relation struct {
	Src      string            `json:"src"`
	Dst      string            `json:"dst"`
	Relation string            `json:"rel"`
	Weight   float32           `json:"weight"`
	Props    map[string]string `json:"props,omitempty"`
}

// The graph's version changes with it, in the same transaction, so a copy is
// current exactly when the versions match. Only one transaction can write at a
// time, so no uncommitted version can equal that of a newer copy.
const graphVersion = "graph version"

func bump(tx *engine.Tx) error {
	n, _, err := kv.Get[uint64](tx, kv.Meta, graphVersion)
	if err != nil {
		return err
	}
	return kv.Put(tx, kv.Meta, graphVersion, n+1)
}

// Connect stores a relation, replacing one with the same ends and name.
func Connect(tx *engine.Tx, e Relation) error {
	if err := put(tx, e); err != nil {
		return err
	}
	return bump(tx)
}

// Disconnect removes a relation, or returns engine.ErrNotFound.
func Disconnect(tx *engine.Tx, src, dst, relation string) error {
	c, err := tx.Collection(kv.Edges)
	if err != nil {
		return err
	}
	if err := c.Delete([]byte(kv.Key(src, dst, relation))); err != nil {
		return err
	}
	return bump(tx)
}

// Names of the routes for relations.
const (
	GraphMemory = "relations: graph in memory"
	GraphBuild  = "relations: load the graph, then use it in memory"
	GraphWalk   = "relations: follow stored relations"
)

// current returns the graph in memory if it matches the transaction.
func (r *Router) current(tx *engine.Tx) (*graph.Index, uint64, error) {
	v, _, err := kv.Get[uint64](tx, kv.Meta, graphVersion)
	if err != nil {
		return nil, 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.graph != nil && r.graphVersion == v {
		return r.graph, v, nil
	}
	return nil, v, nil
}

func (r *Router) load(tx *engine.Tx, version uint64) (*graph.Index, error) {
	g := graph.New()
	err := Relations(tx, "", func(e Relation) error {
		g.Connect(e.Src, e.Dst, e.Relation, e.Weight, e.Props)
		return nil
	})
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !tx.Writable() && (r.graph == nil || version > r.graphVersion) {
		r.graph, r.graphVersion = g, version
	}
	return g, nil
}

// maxWalk is how many stored relations a trace may read before loading the whole
// graph instead. It bounds the time lost by a wrong first choice.
const maxWalk = 1000

// Trace visits what can be reached from an entity, nearest first.
//
// If the graph in memory is out of date, loading it costs time in proportion to
// the whole graph, while most traces touch little of it. So outgoing traces first
// follow the stored relations directly, and load the graph only if that turns out
// to be a long way.
func (r *Router) Trace(tx *engine.Tx, from string, o graph.TraceOptions) (nodes []graph.TraceNode, route string, err error) {
	start := time.Now()
	defer func() {
		if err == nil {
			r.Used(route, len(nodes), time.Since(start))
		}
	}()
	g, version, err := r.current(tx)
	if err != nil {
		return nil, "", err
	}
	if g != nil {
		return g.Trace(from, o), GraphMemory, nil
	}
	if o.Direction == 0 || o.Direction == graph.Outgoing {
		nodes, ok, err := walk(tx, from, o)
		if ok || err != nil {
			return nodes, GraphWalk, err
		}
	}
	if g, err = r.load(tx, version); err != nil {
		return nil, "", err
	}
	return g.Trace(from, o), GraphBuild, nil
}

// walk is graph.Index.Trace on the store. ok is false if it gave up.
func walk(tx *engine.Tx, from string, o graph.TraceOptions) (out []graph.TraceNode, ok bool, err error) {
	if o.MaxDepth <= 0 {
		o.MaxDepth = 3
	}
	seen := map[string]bool{from: true}
	level := []string{from}
	read, full := 0, false
	for depth := 1; depth <= o.MaxDepth && len(level) > 0; depth++ {
		var next []string
		for _, id := range level {
			err := Relations(tx, id, func(e Relation) error {
				if read++; read > maxWalk {
					return engine.ErrStop
				}
				if len(o.Relations) > 0 && !slices.Contains(o.Relations, e.Relation) || e.Weight < o.MinWeight || seen[e.Dst] {
					return nil
				}
				seen[e.Dst] = true
				out = append(out, graph.TraceNode{EntityID: e.Dst, Depth: depth,
					Via: &graph.Edge{Src: e.Src, Dst: e.Dst, Relation: e.Relation, Weight: e.Weight, Props: e.Props}})
				if full = o.Limit > 0 && len(out) >= o.Limit; full {
					return engine.ErrStop
				}
				next = append(next, e.Dst)
				return nil
			})
			if err != nil && !errors.Is(err, engine.ErrStop) {
				return nil, false, err
			}
			if full {
				return out, true, nil
			}
			if read > maxWalk {
				return nil, false, nil
			}
		}
		level = next
	}
	return out, true, nil
}

// Path finds a path with the fewest relations. It searches from both ends, so it
// needs the whole graph.
func (r *Router) Path(tx *engine.Tx, src, dst string, relations ...string) ([]graph.Edge, string, error) {
	start := time.Now()
	g, version, err := r.current(tx)
	if err != nil {
		return nil, "", err
	}
	route := GraphMemory
	if g == nil {
		route = GraphBuild
		if g, err = r.load(tx, version); err != nil {
			return nil, "", err
		}
	}
	path := g.ShortestPath(src, dst, relations...)
	r.Used(route, len(path), time.Since(start))
	return path, route, nil
}

// PlanGraph says which route a TRACE or PATH would take now.
func (r *Router) PlanGraph(tx *engine.Tx, outgoing bool) (string, error) {
	g, _, err := r.current(tx)
	switch {
	case err != nil:
		return "", err
	case g != nil:
		return GraphMemory, nil
	case outgoing:
		return GraphWalk, nil
	}
	return GraphBuild, nil
}
