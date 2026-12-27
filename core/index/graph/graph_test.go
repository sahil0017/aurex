package graph

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/sahil0017/aurex/core/vfs"
)

func TestGraphTraversalShortestPathSubgraphAndPersistence(t *testing.T) {
	g := New()
	g.Connect("acme", "cloud-db", "USES", 0.95, map[string]string{"env": "prod"})
	g.Connect("cloud-db", "raft-cluster", "RUNS_ON", 0.9, nil)
	g.Connect("raft-cluster", "nvme-pool", "STORES_ON", 1.0, nil)
	g.Connect("acme", "fin-agent", "EMPLOYS", 0.8, nil)
	g.Connect("fin-agent", "q3-report", "PRODUCED", 0.99, nil)
	g.Connect("q3-report", "acme", "ABOUT", 1.0, nil) // cycle

	// Incoming neighbors (reverse adjacency).
	in := g.Neighbors("acme", Incoming)
	if len(in) != 1 || in[0].Src != "q3-report" || in[0].Relation != "ABOUT" {
		t.Fatalf("unexpected incoming neighbors: %+v", in)
	}

	// Bidirectional BFS ShortestPath across 3 hops.
	path := g.ShortestPath("acme", "nvme-pool")
	if len(path) != 3 || path[0].Dst != "cloud-db" || path[2].Dst != "nvme-pool" {
		t.Fatalf("unexpected shortest path: %+v", path)
	}

	// Trace with cycle protection and relation filter.
	traced := g.Trace("acme", TraceOptions{MaxDepth: 4, Direction: Outgoing})
	if len(traced) != 5 {
		t.Fatalf("expected 5 reachable entities, got %d: %+v", len(traced), traced)
	}

	// Subgraph extraction around seed.
	sub := g.Subgraph([]string{"cloud-db"}, 1)
	if len(sub) != 2 {
		t.Fatalf("expected 2 edges in 1-hop subgraph around cloud-db, got %d", len(sub))
	}

	// Disconnect and verify.
	if !g.Disconnect("fin-agent", "q3-report", "PRODUCED") {
		t.Fatal("expected disconnect true")
	}
	if g.EdgeCount() != 5 {
		t.Fatalf("edge count=%d want 5", g.EdgeCount())
	}

	// Persist and reload.
	dir := t.TempDir()
	p := filepath.Join(dir, "relations.grp")
	if err := g.Save(vfs.OS{}, dir, p); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := Load(vfs.OS{}, p)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.EdgeCount() != 5 {
		t.Fatalf("loaded edge count=%d want 5", loaded.EdgeCount())
	}
	if lp := loaded.ShortestPath("acme", "nvme-pool"); len(lp) != 3 {
		t.Fatalf("loaded shortest path len=%d want 3", len(lp))
	}
}

func BenchmarkGraphShortestPath(b *testing.B) {
	g := New()
	// Build a 10,000-node layered relation graph.
	for i := range 10_000 {
		src := fmt.Sprintf("n%05d", i)
		g.Connect(src, fmt.Sprintf("n%05d", (i+1)%10_000), "NEXT", 1.0, nil)
		g.Connect(src, fmt.Sprintf("n%05d", (i+97)%10_000), "RELATED", 0.8, nil)
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = g.ShortestPath("n00000", "n00485")
		}
	})
}

func BenchmarkGraphNeighborsParallel(b *testing.B) {
	g := New()
	for i := range 5000 {
		g.Connect("hub", fmt.Sprintf("e%05d", i), "LINKS", 1.0, nil)
		g.Connect(fmt.Sprintf("e%05d", i), "hub", "BACK", 1.0, nil)
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = g.Neighbors("e02500", Both)
		}
	})
}
