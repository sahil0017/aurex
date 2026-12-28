package btree

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/sahil0017/aurex/core/page"
)

type memPager struct {
	size  int
	pages map[page.ID]page.Page
	next  page.ID
	ver   uint64
}

func newMemPager(size int) *memPager {
	return &memPager{size: size, pages: map[page.ID]page.Page{}, next: 1}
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

func TestBTreeLeafLinksAndScanRange(t *testing.T) {
	mp := newMemPager(4096)
	tr, err := Create(mp)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(1, 2))
	const n = 5000
	order := rng.Perm(n)
	for _, i := range order {
		if err := tr.Put(fmt.Appendf(nil, "k%06d", i), fmt.Appendf(nil, "v%06d", i)); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
	}
	if _, err := tr.Check(func(page.ID) error { return nil }); err != nil {
		t.Fatalf("check after inserts: %v", err)
	}

	// Delete half the keys to trigger leaf merges and verify leaf links stay intact.
	for i := 0; i < n; i += 2 {
		ok, err := tr.Delete(fmt.Appendf(nil, "k%06d", i))
		if err != nil || !ok {
			t.Fatalf("delete %d: ok=%v err=%v", i, ok, err)
		}
	}
	if _, err := tr.Check(func(page.ID) error { return nil }); err != nil {
		t.Fatalf("check after deletes: %v", err)
	}

	// Verify ScanRange matches expected odd keys in [1000, 2000).
	got := 0
	err = tr.ScanRange([]byte("k001000"), []byte("k002000"), func(k, v []byte) error {
		wantK := fmt.Sprintf("k%06d", 1001+got*2)
		if string(k) != wantK {
			t.Fatalf("scan pos %d: got %q want %q", got, k, wantK)
		}
		got++
		return nil
	})
	if err != nil {
		t.Fatalf("ScanRange: %v", err)
	}
	if got != 500 {
		t.Fatalf("ScanRange count=%d want 500", got)
	}

	// Verify GetInto buffer reuse.
	buf := make([]byte, 0, 32)
	v, ok, err := tr.GetInto([]byte("k001001"), buf)
	if err != nil || !ok || string(v) != "v001001" {
		t.Fatalf("GetInto: ok=%v err=%v val=%q", ok, err, v)
	}
}

func BenchmarkBTreeScanRange(b *testing.B) {
	mp := newMemPager(8192)
	tr, _ := Create(mp)
	val := make([]byte, 64)
	for i := range 50_000 {
		_ = tr.Put(fmt.Appendf(nil, "%08d", i), val)
	}
	start, end := []byte("00010000"), []byte("00011000")
	b.ResetTimer()
	for b.Loop() {
		count := 0
		_ = tr.ScanRange(start, end, func(_, _ []byte) error {
			count++
			return nil
		})
	}
}
