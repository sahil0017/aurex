package router

import (
	"strings"
	"sync"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/index/graph"
	"github.com/sahil0017/aurex/internal/kv"
)

// graphCopy is the graph in memory. What transactions change is noted when they commit,
// and is made to the copy when next it is needed, so that a change costs what it changes
// and not a reading of the whole graph.
//
// The notes are only a short cut. If there is a gap in them, the graph is loaded again.
type graphCopy struct {
	mu      sync.RWMutex // held for reading while the index is used
	index   *graph.Index // nil if there is none
	version uint64       // of the graph that index is a copy of
	noted   []*changes   // committed since then, each following the one before
	size    int          // edges in noted
	open    map[*engine.Tx]*changes
}

// changes are what one transaction has done to the graph.
type changes struct {
	from, to uint64 // the graph's version before and after
	edges    []change
	partial  bool // edges does not hold all of them
}

type change struct {
	Relation
	gone bool
}

// Fewer noted changes than this are always kept. More are kept only up to a share of the
// graph's size, as loading it again is then quicker.
const minNoted = 1000

// The graph's version changes with it, in the same transaction, so a copy is current
// exactly when the versions match, for a transaction that has not itself changed the
// graph. One that has is never given the copy, as another, committed since it began, may
// have used the same version for something else.
const graphVersion = "graph version"

func (r *Router) changed(tx *engine.Tx, x change) error {
	was, _, err := kv.Get[uint64](tx, kv.Meta, graphVersion)
	if err != nil {
		return err
	}
	if err := kv.Put(tx, kv.Meta, graphVersion, was+1); err != nil {
		return err
	}
	g := &r.graph
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.open[tx]
	if c == nil {
		c = &changes{from: was}
		g.open[tx] = c
		tx.OnEnd(func(committed bool) { g.ended(tx, committed) })
	}
	c.to = was + 1
	// The store orders names that hold NUL differently, though no statement can give one.
	c.partial = c.partial || g.index == nil || len(c.edges) >= g.limit() || strings.Contains(x.Src+x.Dst+x.Relation.Relation, "\x00")
	if c.partial {
		c.edges = nil
	} else {
		c.edges = append(c.edges, x)
	}
	return nil
}

func (g *graphCopy) limit() int { return max(minNoted, g.index.EdgeCount()/4) }

func (g *graphCopy) ended(tx *engine.Tx, committed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.open[tx]
	delete(g.open, tx)
	if !committed || g.index == nil || c.to <= g.version {
		return // or it was loaded since the commit
	}
	last := g.version
	if n := len(g.noted); n > 0 {
		last = g.noted[n-1].to
	}
	if c.partial || c.from != last || g.size+len(c.edges) > g.limit() {
		g.index, g.noted, g.size = nil, nil, 0
		return
	}
	g.noted = append(g.noted, c)
	g.size += len(c.edges)
}

// catchUp makes the noted changes up to a version.
func (g *graphCopy) catchUp(version uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for len(g.noted) > 0 && g.noted[0].to <= version {
		c := g.noted[0]
		for _, x := range c.edges {
			if x.gone {
				g.index.Disconnect(x.Src, x.Dst, x.Relation.Relation)
			} else {
				g.index.Connect(x.Src, x.Dst, x.Relation.Relation, x.Weight, x.Props)
			}
		}
		g.version = c.to
		g.size -= len(c.edges)
		g.noted[0] = nil
		g.noted = g.noted[1:]
	}
}

// inMemory calls use with the graph in memory if it is what the transaction sees, and
// otherwise reports that it is not. use must not keep the graph.
func (r *Router) inMemory(tx *engine.Tx, use func(*graph.Index)) (version uint64, ok bool, err error) {
	version, _, err = kv.Get[uint64](tx, kv.Meta, graphVersion)
	if err != nil {
		return 0, false, err
	}
	g := &r.graph
	for try := 0; ; try++ {
		g.mu.RLock()
		if g.index == nil || g.open[tx] != nil {
			g.mu.RUnlock()
			return version, false, nil
		}
		if g.version == version {
			defer g.mu.RUnlock()
			use(g.index)
			return version, true, nil
		}
		behind := len(g.noted) > 0 && g.noted[0].to <= version
		g.mu.RUnlock()
		if !behind || try > 0 {
			return version, false, nil
		}
		g.catchUp(version)
	}
}

// load reads the whole graph, calls use with it, and keeps it if it is the newest.
func (r *Router) load(tx *engine.Tx, version uint64, use func(*graph.Index)) error {
	index := graph.New()
	err := Relations(tx, "", func(e Relation) error {
		index.Connect(e.Src, e.Dst, e.Relation, e.Weight, e.Props)
		return nil
	})
	if err != nil {
		return err
	}
	use(index)
	g := &r.graph
	g.mu.Lock()
	defer g.mu.Unlock()
	if !tx.Writable() && (g.index == nil || version > g.version) {
		g.index, g.version = index, version
		for len(g.noted) > 0 && g.noted[0].to <= version {
			g.size -= len(g.noted[0].edges)
			g.noted = g.noted[1:]
		}
	}
	return nil
}

// Connect stores a relation, replacing one with the same ends and name.
func (r *Router) Connect(tx *engine.Tx, e Relation) error {
	if err := put(tx, e); err != nil {
		return err
	}
	return r.changed(tx, change{Relation: e})
}

// Disconnect removes a relation, or returns engine.ErrNotFound.
func (r *Router) Disconnect(tx *engine.Tx, src, dst, relation string) error {
	c, err := tx.Collection(kv.Edges)
	if err != nil {
		return err
	}
	if err := c.Delete([]byte(kv.Key(src, dst, relation))); err != nil {
		return err
	}
	return r.changed(tx, change{Relation{Src: src, Dst: dst, Relation: relation}, true})
}
