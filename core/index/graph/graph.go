// Package graph implements an in-memory, durable bidirectional relational graph
// index optimized for fast entity-relationship retrieval, multi-hop Trace
// traversals, bidirectional BFS ShortestPath queries, and k-hop Subgraph
// extraction for hybrid cognitive/vector retrieval.
package graph

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/vfs"
)

const (
	graphMagic   = "AUREXGRP"
	graphVersion = 1
)

var (
	le         = binary.LittleEndian
	ErrCorrupt = errors.New("graph: corrupt snapshot")
)

type Direction uint8

const (
	Outgoing Direction = 1
	Incoming Direction = 2
	Both     Direction = 3
)

// Edge represents a typed, weighted directed relationship between two entities.
type Edge struct {
	Src      string
	Dst      string
	Relation string
	Weight   float32
	Props    map[string]string
}

type edgeKey struct {
	src, dst, rel string
}

// TraceOptions configures multi-hop relational traversal (AQL TRACE).
type TraceOptions struct {
	MaxDepth  int
	Direction Direction
	Relations []string // empty means all relations
	MinWeight float32
	Limit     int // 0 means unlimited
}

// TraceNode is a visited entity along with its hop distance and incoming edge.
type TraceNode struct {
	EntityID string
	Depth    int
	Via      *Edge
}

// Index is a concurrent-read-safe relational graph with dual adjacency lists
// (outgoing + incoming). The lists are in order, so what a traversal finds, and in which
// order, depends only on the edges and not on how the graph came to have them.
type Index struct {
	mu    sync.RWMutex
	edges map[edgeKey]*Edge
	out   map[string][]*Edge // src -> outgoing edges, by dst and relation
	in    map[string][]*Edge // dst -> incoming edges, by src and relation
}

// New creates an empty relational graph index.
func New() *Index {
	return &Index{
		edges: make(map[edgeKey]*Edge),
		out:   make(map[string][]*Edge),
		in:    make(map[string][]*Edge),
	}
}

// Connect adds or updates a directed relationship (src -[relation]-> dst).
func (g *Index) Connect(src, dst, relation string, weight float32, props map[string]string) {
	if weight == 0 {
		weight = 1.0
	}
	var pcopy map[string]string
	if len(props) > 0 {
		pcopy = make(map[string]string, len(props))
		for k, v := range props {
			pcopy[k] = v
		}
	}
	k := edgeKey{src, dst, relation}

	g.mu.Lock()
	defer g.mu.Unlock()

	if existing, ok := g.edges[k]; ok {
		existing.Weight = weight
		existing.Props = pcopy
		return
	}
	e := &Edge{Src: src, Dst: dst, Relation: relation, Weight: weight, Props: pcopy}
	g.edges[k] = e
	g.out[src] = addEdge(g.out[src], e)
	g.in[dst] = addEdge(g.in[dst], e)
}

// Disconnect removes a specific directed relationship, reporting whether it existed.
func (g *Index) Disconnect(src, dst, relation string) bool {
	k := edgeKey{src, dst, relation}
	g.mu.Lock()
	defer g.mu.Unlock()

	e, ok := g.edges[k]
	if !ok {
		return false
	}
	delete(g.edges, k)
	g.out[src] = removeEdge(g.out[src], e)
	if len(g.out[src]) == 0 {
		delete(g.out, src)
	}
	g.in[dst] = removeEdge(g.in[dst], e)
	if len(g.in[dst]) == 0 {
		delete(g.in, dst)
	}
	return true
}

// compareEdges orders the edges of one list, which have one end in common.
func compareEdges(a, b *Edge) int {
	return cmp.Or(strings.Compare(a.Src, b.Src), strings.Compare(a.Dst, b.Dst), strings.Compare(a.Relation, b.Relation))
}

func addEdge(list []*Edge, e *Edge) []*Edge {
	if n := len(list); n == 0 || compareEdges(list[n-1], e) < 0 {
		return append(list, e) // edges are loaded in order
	}
	i, _ := slices.BinarySearchFunc(list, e, compareEdges)
	return slices.Insert(list, i, e)
}

func removeEdge(list []*Edge, e *Edge) []*Edge {
	if i, ok := slices.BinarySearchFunc(list, e, compareEdges); ok {
		return slices.Delete(list, i, i+1)
	}
	return list
}

func cloneEdge(e *Edge) Edge {
	out := Edge{Src: e.Src, Dst: e.Dst, Relation: e.Relation, Weight: e.Weight}
	if len(e.Props) > 0 {
		out.Props = make(map[string]string, len(e.Props))
		for k, v := range e.Props {
			out.Props[k] = v
		}
	}
	return out
}

// EdgeCount returns the total number of directed edges in the graph.
func (g *Index) EdgeCount() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return len(g.edges)
}

func relSet(relations []string) map[string]struct{} {
	if len(relations) == 0 {
		return nil
	}
	m := make(map[string]struct{}, len(relations))
	for _, r := range relations {
		m[r] = struct{}{}
	}
	return m
}

// Neighbors returns all incident edges of entityID matching dir and optional relations.
func (g *Index) Neighbors(entityID string, dir Direction, relations ...string) []Edge {
	if dir == 0 {
		dir = Outgoing
	}
	allow := relSet(relations)

	g.mu.RLock()
	defer g.mu.RUnlock()

	var out []Edge
	appendFrom := func(list []*Edge) {
		for _, e := range list {
			if allow != nil {
				if _, ok := allow[e.Relation]; !ok {
					continue
				}
			}
			out = append(out, cloneEdge(e))
		}
	}
	if dir == Outgoing || dir == Both {
		appendFrom(g.out[entityID])
	}
	if dir == Incoming || dir == Both {
		appendFrom(g.in[entityID])
	}
	return out
}

// Trace performs breadth-first multi-hop traversal starting from startID.
func (g *Index) Trace(startID string, opts TraceOptions) []TraceNode {
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = 3
	}
	if opts.Direction == 0 {
		opts.Direction = Outgoing
	}
	allow := relSet(opts.Relations)

	g.mu.RLock()
	defer g.mu.RUnlock()

	visited := map[string]bool{startID: true}
	type qItem struct {
		id    string
		depth int
	}
	queue := []qItem{{id: startID, depth: 0}}
	var results []TraceNode

	visitEdge := func(e *Edge, nextID string, depth int) bool {
		if allow != nil {
			if _, ok := allow[e.Relation]; !ok {
				return false
			}
		}
		if e.Weight < opts.MinWeight {
			return false
		}
		if visited[nextID] {
			return false
		}
		visited[nextID] = true
		ec := cloneEdge(e)
		results = append(results, TraceNode{EntityID: nextID, Depth: depth, Via: &ec})
		if opts.Limit > 0 && len(results) >= opts.Limit {
			return true
		}
		if depth < opts.MaxDepth {
			queue = append(queue, qItem{id: nextID, depth: depth})
		}
		return false
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		nextDepth := cur.depth + 1
		if opts.Direction == Outgoing || opts.Direction == Both {
			for _, e := range g.out[cur.id] {
				if visitEdge(e, e.Dst, nextDepth) {
					return results
				}
			}
		}
		if opts.Direction == Incoming || opts.Direction == Both {
			for _, e := range g.in[cur.id] {
				if visitEdge(e, e.Src, nextDepth) {
					return results
				}
			}
		}
	}
	return results
}

// ShortestPath finds a minimum-hop path from srcID to dstID using
// bidirectional BFS (expanding from both endpoints simultaneously for O(b^(d/2))
// retrieval). Returns nil if no path exists.
func (g *Index) ShortestPath(srcID, dstID string, relations ...string) []Edge {
	if srcID == dstID {
		return nil
	}
	allow := relSet(relations)

	g.mu.RLock()
	defer g.mu.RUnlock()

	// Forward frontier (from src via outgoing edges) & backward frontier (from dst via incoming edges).
	fwdParent := map[string]*Edge{srcID: nil}
	bwdParent := map[string]*Edge{dstID: nil}
	fwdQ := []string{srcID}
	bwdQ := []string{dstID}
	meet := ""

	matchRel := func(r string) bool {
		if allow == nil {
			return true
		}
		_, ok := allow[r]
		return ok
	}

	for len(fwdQ) > 0 && len(bwdQ) > 0 && meet == "" {
		if len(fwdQ) <= len(bwdQ) {
			next := make([]string, 0, len(fwdQ)*2)
			for _, u := range fwdQ {
				for _, e := range g.out[u] {
					if !matchRel(e.Relation) {
						continue
					}
					if _, seen := fwdParent[e.Dst]; seen {
						continue
					}
					fwdParent[e.Dst] = e
					if _, hit := bwdParent[e.Dst]; hit {
						meet = e.Dst
						break
					}
					next = append(next, e.Dst)
				}
				if meet != "" {
					break
				}
			}
			fwdQ = next
		} else {
			next := make([]string, 0, len(bwdQ)*2)
			for _, v := range bwdQ {
				for _, e := range g.in[v] {
					if !matchRel(e.Relation) {
						continue
					}
					if _, seen := bwdParent[e.Src]; seen {
						continue
					}
					bwdParent[e.Src] = e
					if _, hit := fwdParent[e.Src]; hit {
						meet = e.Src
						break
					}
					next = append(next, e.Src)
				}
				if meet != "" {
					break
				}
			}
			bwdQ = next
		}
	}

	if meet == "" {
		return nil
	}

	// Reconstruct src -> meet.
	var left []Edge
	for cur := meet; cur != srcID; {
		e := fwdParent[cur]
		left = append(left, cloneEdge(e))
		cur = e.Src
	}
	for i, j := 0, len(left)-1; i < j; i, j = i+1, j-1 {
		left[i], left[j] = left[j], left[i]
	}
	// Reconstruct meet -> dst.
	for cur := meet; cur != dstID; {
		e := bwdParent[cur]
		left = append(left, cloneEdge(e))
		cur = e.Dst
	}
	return left
}

// Subgraph extracts all unique edges within maxDepth hops (in Both directions)
// around the given seed entities — ideal for GraphRAG / hybrid cognitive recall.
func (g *Index) Subgraph(seeds []string, maxDepth int, relations ...string) []Edge {
	if maxDepth <= 0 || len(seeds) == 0 {
		return nil
	}
	allow := relSet(relations)

	g.mu.RLock()
	defer g.mu.RUnlock()

	visited := make(map[string]bool, len(seeds))
	seenEdges := make(map[edgeKey]bool)
	type qItem struct {
		id    string
		depth int
	}
	queue := make([]qItem, 0, len(seeds))
	for _, s := range seeds {
		if !visited[s] {
			visited[s] = true
			queue = append(queue, qItem{id: s, depth: 0})
		}
	}

	var out []Edge
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.depth >= maxDepth {
			continue
		}
		for _, list := range [][]*Edge{g.out[cur.id], g.in[cur.id]} {
			for _, e := range list {
				if allow != nil {
					if _, ok := allow[e.Relation]; !ok {
						continue
					}
				}
				ek := edgeKey{e.Src, e.Dst, e.Relation}
				if !seenEdges[ek] {
					seenEdges[ek] = true
					out = append(out, cloneEdge(e))
				}
				nb := e.Dst
				if nb == cur.id {
					nb = e.Src
				}
				if !visited[nb] {
					visited[nb] = true
					queue = append(queue, qItem{id: nb, depth: cur.depth + 1})
				}
			}
		}
	}
	return out
}

// Save atomically persists the relational graph to path with a CRC-32C checksum.
func (g *Index) Save(fs vfs.FS, dir, path string) error {
	g.mu.RLock()
	var buf []byte
	buf = append(buf, graphMagic...)
	buf = le.AppendUint32(buf, graphVersion)
	buf = le.AppendUint64(buf, uint64(len(g.edges)))

	writeStr := func(s string) {
		buf = le.AppendUint32(buf, uint32(len(s)))
		buf = append(buf, s...)
	}
	for _, e := range g.edges {
		writeStr(e.Src)
		writeStr(e.Dst)
		writeStr(e.Relation)
		buf = le.AppendUint32(buf, math.Float32bits(e.Weight))
		buf = le.AppendUint32(buf, uint32(len(e.Props)))
		if len(e.Props) > 0 {
			keys := make([]string, 0, len(e.Props))
			for k := range e.Props {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				writeStr(k)
				writeStr(e.Props[k])
			}
		}
	}
	g.mu.RUnlock()

	buf = le.AppendUint32(buf, page.Checksum(buf))

	tmp := path + ".tmp"
	f, err := fs.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt(buf, 0); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := fs.Rename(tmp, path); err != nil {
		return err
	}
	return fs.SyncDir(dir)
}

// Load restores a relational graph previously written by Save.
func Load(fs vfs.FS, path string) (*Index, error) {
	f, err := fs.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	size, err := f.Size()
	if err != nil || size < 24 {
		return nil, ErrCorrupt
	}
	buf := make([]byte, size)
	if n, err := f.ReadAt(buf, 0); err != nil && !(errors.Is(err, io.EOF) && n == len(buf)) {
		return nil, err
	}
	body := buf[:len(buf)-4]
	if le.Uint32(buf[len(buf)-4:]) != page.Checksum(body) {
		return nil, fmt.Errorf("%w: checksum mismatch", ErrCorrupt)
	}
	if string(body[:8]) != graphMagic || le.Uint32(body[8:12]) != graphVersion {
		return nil, ErrCorrupt
	}
	count := le.Uint64(body[12:20])
	pos := 20
	readStr := func() (string, error) {
		if pos+4 > len(body) {
			return "", ErrCorrupt
		}
		n := int(le.Uint32(body[pos:]))
		pos += 4
		if pos+n > len(body) {
			return "", ErrCorrupt
		}
		s := string(body[pos : pos+n])
		pos += n
		return s, nil
	}

	g := New()
	for range count {
		src, err := readStr()
		if err != nil {
			return nil, err
		}
		dst, err := readStr()
		if err != nil {
			return nil, err
		}
		rel, err := readStr()
		if err != nil {
			return nil, err
		}
		if pos+8 > len(body) {
			return nil, ErrCorrupt
		}
		w := math.Float32frombits(le.Uint32(body[pos:]))
		nProps := int(le.Uint32(body[pos+4:]))
		pos += 8
		var props map[string]string
		if nProps > 0 {
			props = make(map[string]string, nProps)
			for range nProps {
				k, err := readStr()
				if err != nil {
					return nil, err
				}
				v, err := readStr()
				if err != nil {
					return nil, err
				}
				props[k] = v
			}
		}
		g.Connect(src, dst, rel, w, props)
	}
	if pos != len(body) {
		return nil, ErrCorrupt
	}
	return g, nil
}
