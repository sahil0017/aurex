package perf

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sahil0017/aurex/core/index/bloom"
	"github.com/sahil0017/aurex/core/index/graph"
	"github.com/sahil0017/aurex/core/index/hash"
)

func BenchmarkBloomMayContain(b *testing.B) {
	f := bloom.New(100_000, 0.01)
	f.Add([]byte("benchmark-key-00001"))
	miss := []byte("benchmark-miss-99999")
	b.ResetTimer()
	for b.Loop() {
		_ = f.MayContain(miss)
	}
}

func BenchmarkHashGetParallel(b *testing.B) {
	idx := hash.New()
	val := []byte("value-payload")
	for i := range 100_000 {
		idx.Put(fmt.Appendf(nil, "%010d", i), val)
	}
	var ctr atomic.Uint64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var buf [10]byte
		for pb.Next() {
			k := fmt.Appendf(buf[:0], "%010d", (ctr.Add(1)*7919)%100_000)
			_, _ = idx.Get(k)
		}
	})
}

func BenchmarkGraphNeighborsParallel(b *testing.B) {
	g := graph.New()
	for i := range 5000 {
		g.Connect("hub", fmt.Sprintf("e%05d", i), "LINKS", 1.0, nil)
		g.Connect(fmt.Sprintf("e%05d", i), "hub", "BACK", 1.0, nil)
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = g.Neighbors("e02500", graph.Both)
		}
	})
}

func BenchmarkGraphShortestPath(b *testing.B) {
	g := graph.New()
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
