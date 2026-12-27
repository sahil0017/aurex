package page

import (
	"bytes"
	"errors"
	"math/rand"
	"testing"
)

// Random edits must match a plain slice of cells, including across compaction.
func TestCellsMatchModel(t *testing.T) {
	for _, size := range []int{MinSize, MaxSize} {
		rng := rand.New(rand.NewSource(1))
		p := New(size, 7, Leaf)
		var model [][]byte
		used := 0
		for range 20000 {
			if len(model) > 0 && rng.Intn(5) < 2 {
				i := rng.Intn(len(model))
				p.Remove(i)
				used -= len(model[i]) + SlotSize
				model = append(model[:i], model[i+1:]...)
			} else {
				c := make([]byte, rng.Intn(size/8))
				rng.Read(c)
				i := rng.Intn(len(model) + 1)
				ok := p.Insert(i, c)
				if fits := used+len(c)+SlotSize <= p.Capacity(); ok != fits {
					t.Fatalf("Insert = %v, but fits = %v", ok, fits)
				}
				if ok {
					used += len(c) + SlotSize
					model = append(model[:i], append([][]byte{c}, model[i:]...)...)
				}
			}
			if p.Count() != len(model) || p.Used() != used {
				t.Fatalf("count %d used %d, want %d %d", p.Count(), p.Used(), len(model), used)
			}
			for i, c := range model {
				if !bytes.Equal(p.Cell(i), c) {
					t.Fatalf("cell %d differs", i)
				}
			}
		}
	}
}

func TestVerify(t *testing.T) {
	p := New(MinSize, 3, Leaf)
	p.Insert(0, []byte("hello"))
	p.Seal()
	if err := p.Verify(3); err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(4); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("misplaced page: %v", err)
	}
	for i := range p {
		p[i] ^= 0x10
		if err := p.Verify(3); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("flip in byte %d not detected", i)
		}
		p[i] ^= 0x10
	}
}
