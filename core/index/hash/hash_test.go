package hash

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sahil0017/aurex/core/vfs"
)

func TestHashIndexConcurrencyAndPersistence(t *testing.T) {
	idx := New()
	const workers = 8
	const perWorker = 1000

	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range perWorker {
				k := fmt.Appendf(nil, "k-%d-%05d", id, i)
				v := fmt.Appendf(nil, "v-%d-%05d", id, i)
				idx.Put(k, v)
				got, err := idx.Get(k)
				if err != nil || string(got) != string(v) {
					t.Errorf("get %s: err=%v got=%q", k, err, got)
					return
				}
			}
		}(w)
	}
	wg.Wait()

	if idx.Len() != workers*perWorker {
		t.Fatalf("len=%d want %d", idx.Len(), workers*perWorker)
	}
	if !idx.Delete([]byte("k-0-00000")) || idx.Delete([]byte("k-0-00000")) {
		t.Fatal("delete return value mismatch")
	}
	if _, err := idx.Get([]byte("k-0-00000")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "index.hsh")
	if err := idx.Save(vfs.OS{}, dir, path); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := Load(vfs.OS{}, path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.Len() != idx.Len() {
		t.Fatalf("loaded len=%d want %d", loaded.Len(), idx.Len())
	}
	got, err := loaded.Get([]byte("k-3-00420"))
	if err != nil || string(got) != "v-3-00420" {
		t.Fatalf("loaded get: err=%v got=%q", err, got)
	}
}

func BenchmarkHashGetParallel(b *testing.B) {
	idx := New()
	for i := range 100_000 {
		idx.Put(fmt.Appendf(nil, "%010d", i), []byte("value-payload"))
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
