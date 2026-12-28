package perf

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/index/btree"
	"github.com/sahil0017/aurex/core/page"
)

func openBenchDB(b *testing.B, n int) *engine.DB {
	b.Helper()
	db, err := engine.Open(b.TempDir(), engine.Options{})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	if err := db.Update(func(tx *engine.Tx) error {
		c, err := tx.CreateCollection("c")
		if err != nil {
			return err
		}
		val := make([]byte, 100)
		for i := range n {
			if err := c.Put(fmt.Appendf(nil, "%010d", i), val); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	return db
}

func BenchmarkEngineGet(b *testing.B) {
	db := openBenchDB(b, 100_000)
	var key [10]byte
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		k := fmt.Appendf(key[:0], "%010d", (i*7919)%100_000)
		if err := db.View(func(tx *engine.Tx) error {
			c, err := tx.Collection("c")
			if err != nil {
				return err
			}
			_, err = c.Get(k)
			return err
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEngineGetParallel(b *testing.B) {
	db := openBenchDB(b, 100_000)
	var ctr atomic.Uint64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var key [10]byte
		for pb.Next() {
			k := fmt.Appendf(key[:0], "%010d", (ctr.Add(1)*7919)%100_000)
			if err := db.View(func(tx *engine.Tx) error {
				c, err := tx.Collection("c")
				if err != nil {
					return err
				}
				_, err = c.Get(k)
				return err
			}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkEngineDurableCommit(b *testing.B) {
	db := openBenchDB(b, 100_000)
	val := make([]byte, 100)
	var key [10]byte
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		k := fmt.Appendf(key[:0], "%010d", (i*7919)%100_000)
		if err := db.Update(func(tx *engine.Tx) error {
			c, err := tx.Collection("c")
			if err != nil {
				return err
			}
			return c.Put(k, val)
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEngineBatchCommitParallel(b *testing.B) {
	db := openBenchDB(b, 100_000)
	var ctr atomic.Uint64
	val := make([]byte, 100)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var key [10]byte
		for pb.Next() {
			k := fmt.Appendf(key[:0], "%010d", (ctr.Add(1)*7919)%100_000)
			if err := db.Batch(func(tx *engine.Tx) error {
				c, err := tx.Collection("c")
				if err != nil {
					return err
				}
				return c.Put(k, val)
			}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkEngineBulkPut(b *testing.B) {
	db := openBenchDB(b, 0)
	val := make([]byte, 100)
	i := 0
	b.ResetTimer()
	for b.Loop() {
		if err := db.Update(func(tx *engine.Tx) error {
			c, err := tx.Collection("c")
			if err != nil {
				return err
			}
			for range 1000 {
				i++
				if err := c.Put(fmt.Appendf(nil, "%010d", i), val); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(i)/b.Elapsed().Seconds(), "records/s")
}

type memPager struct {
	size  int
	pages map[page.ID]page.Page
	next  page.ID
	ver   uint64
}

func (m *memPager) PageSize() int                      { return m.size }
func (m *memPager) Version() uint64                    { return m.ver }
func (m *memPager) Rest() error                        { return nil }
func (m *memPager) Page(id page.ID) (page.Page, error) { return m.pages[id], nil }
func (m *memPager) Mut(id page.ID) (page.Page, error)  { m.ver++; return m.pages[id], nil }
func (m *memPager) Free(id page.ID) error              { m.ver++; delete(m.pages, id); return nil }
func (m *memPager) Alloc(t page.Type) (page.Page, error) {
	m.ver++
	id := m.next
	m.next++
	p := page.New(m.size, id, t)
	m.pages[id] = p
	return p, nil
}

func BenchmarkBTreeScanRange(b *testing.B) {
	mp := &memPager{size: 8192, pages: map[page.ID]page.Page{}, next: 1}
	tr, err := btree.Create(mp)
	if err != nil {
		b.Fatal(err)
	}
	val := make([]byte, 64)
	for i := range 50_000 {
		_ = tr.Put(fmt.Appendf(nil, "%08d", i), val)
	}
	start, end := []byte("00010000"), []byte("00011000")
	b.ResetTimer()
	for b.Loop() {
		_ = tr.ScanRange(start, end, func(_, _ []byte) error { return nil })
	}
}
