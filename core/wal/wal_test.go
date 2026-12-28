package wal

import (
	"bytes"
	"errors"
	"math/rand"
	"testing"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/vfs"
)

const size = 32768

func numbered(id page.ID, tx byte) page.Page {
	p := page.New(size, id, page.Overflow)
	r := rand.New(rand.NewSource(int64(id)))
	r.Read(p.Body())
	p.Body()[100] = tx
	p.Seal()
	return p
}

func each(cs []Change) func(func(Change, error) bool) {
	return func(yield func(Change, error) bool) {
		for _, c := range cs {
			if !yield(c, nil) {
				return
			}
		}
	}
}

// commits writes a small transaction, one that takes several writes, and another that
// changes a few bytes of those pages. It returns how many were acknowledged.
func commits(fs vfs.FS) (int, error) {
	l, err := Create(fs, "/wal", size, Position{Seq: 1, LSN: 7})
	if err != nil {
		return 0, err
	}
	const many = 3*chunk/size + 5
	first := []Change{{nil, numbered(0, 1)}}
	var second, third []Change
	for id := range page.ID(many) {
		second = append(second, Change{nil, numbered(id, 2)})
		if id%3 == 0 {
			third = append(third, Change{numbered(id, 2), numbered(id, 3)})
		}
	}
	for i, cs := range [][]Change{first, second, third} {
		if any, err := l.Commit(each(cs)); err != nil || !any {
			return i, err
		}
	}
	return 3, nil
}

func state(t *testing.T, fs vfs.FS) (tx uint64, pages map[page.ID]byte, err error) {
	t.Helper()
	pages = map[page.ID]byte{}
	end, n, _, err := Replay(fs, "/wal", size, func(p page.Page) error {
		tx := p.Body()[100]
		if !bytes.Equal(p, numbered(p.ID(), tx)) {
			t.Errorf("page %d is not as written", p.ID())
		}
		pages[p.ID()] = tx
		return nil
	})
	if err == nil && n != len(pages) {
		t.Errorf("%d pages, but %d were given", n, len(pages))
	}
	return end.LastTx, pages, err
}

// Cut the power at each operation, many times over since what survives is random.
func TestLargeCommitCrash(t *testing.T) {
	probe := vfs.NewMem()
	if n, err := commits(probe); n != 3 || err != nil {
		t.Fatal(n, err)
	}
	total := probe.Ops()
	seen := map[uint64]int{}
	for at := 1; at <= total+1; at++ {
		fs := vfs.NewMem()
		fs.CrashAt(at)
		acked, _ := commits(fs)
		for v := range int64(8) {
			after := fs.AfterCrash(rand.New(rand.NewSource(v)))
			tx, pages, err := state(t, after)
			if err != nil {
				t.Fatalf("crash at %d of %d: %v", at, total, err)
			}
			if tx != uint64(acked) && tx != uint64(acked)+1 {
				t.Fatalf("crash at %d of %d: %d transactions are left of %d", at, total, tx, acked)
			}
			seen[tx]++
			for id, last := range pages {
				want := min(tx, 2)
				if tx == 3 && id%3 == 0 {
					want = 3
				}
				if uint64(last) != want {
					t.Fatalf("crash at %d of %d: page %d is from transaction %d, not %d", at, total, id, last, want)
				}
			}
		}
	}
	t.Log(total, "operations; transactions left:", seen)
	if len(seen) != 4 {
		t.Error("the test did not reach every case")
	}
}

// Damage before a later transaction is reported, and at the end it is not damage but
// what is left of a commit.
func TestDamage(t *testing.T) {
	for _, x := range []struct {
		off  int64
		want error
	}{{segHeader + 30, page.ErrCorrupt}, {segHeader + 2*chunk, page.ErrCorrupt}, {-10, nil}} {
		fs := vfs.NewMem()
		if _, err := commits(fs); err != nil {
			t.Fatal(err)
		}
		if x.off < 0 {
			f, _ := fs.Open("/wal/" + segName(1))
			n, _ := f.Size()
			x.off += n
		}
		fs.Corrupt("/wal/"+segName(1), x.off)
		tx, _, err := state(t, fs)
		if !errors.Is(err, x.want) || err == nil && tx != 2 {
			t.Errorf("damage at %d gives transaction %d, %v", x.off, tx, err)
		}
	}
}

func TestNothingToCommit(t *testing.T) {
	fs := vfs.NewMem()
	l, err := Create(fs, "/wal", size, Position{Seq: 1})
	if err != nil {
		t.Fatal(err)
	}
	if any, err := l.Commit(each(nil)); any || err != nil || l.Size() != 0 {
		t.Error(any, err, l.Size())
	}
}
