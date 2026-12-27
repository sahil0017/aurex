package engine

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"

	"github.com/sahil0017/aurex/core/vfs"
)

// readList also checks how a list is stored: in order, without overlap or repeats.
func readList(t *testing.T, c *Collection, name string) []uint64 {
	t.Helper()
	var out []uint64
	must(t, c.Each([]byte(name), []byte(name+"\xff"), func(k, v []byte) (err error) {
		rest := k[len(name):]
		if !IsBlock(rest) {
			return nil
		}
		if len(v) > blockSize+9 {
			t.Fatalf("a block of %d bytes", len(v))
		}
		out, err = AppendBlock(out, rest, v)
		return err
	}))
	for i := 1; i < len(out); i++ {
		if out[i-1] >= out[i] {
			t.Fatalf("list %q is not in order at %d", name, i)
		}
	}
	return out
}

// Lists match sets, whatever order numbers arrive in, next to ordinary entries whose
// keys start with the same name, and after rollbacks and reopening.
func TestLists(t *testing.T) {
	for seed := range int64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewSource(seed))
			fs := vfs.NewMem()
			o := Options{PageSize: 4096, CachePages: 16}
			db := openMem(t, fs, o)
			must(t, db.Update(func(tx *Tx) error { _, err := tx.CreateCollection("c"); return err }))
			names := []string{"a\x00", "ab\x00", "b\x00", "\xffz\x00"}
			want := map[string]map[uint64]bool{}
			for _, n := range names {
				want[n] = map[uint64]bool{}
			}
			next := uint64(1)
			for round := range 150 {
				type added struct {
					name string
					n    uint64
				}
				var adds []added
				abort := rng.Intn(6) == 0
				stop := fmt.Errorf("stop")
				err := db.Update(func(tx *Tx) error {
					c, err := tx.Collection("c")
					must(t, err)
					for range rng.Intn(400) {
						a := added{name: names[rng.Intn(len(names))]}
						switch rng.Intn(8) {
						case 0:
							a.n = rng.Uint64() >> rng.Intn(64) // any size
						case 1:
							a.n = uint64(rng.Intn(3000)) // among those there
						case 2:
							a.n = []uint64{0, 255, 256, 65535, 65536, math.MaxUint64}[rng.Intn(6)]
						default:
							next += uint64(rng.Intn(3))
							a.n = next
						}
						adds = append(adds, a)
						must(t, c.AddLater([]byte(a.name), a.n))
						if rng.Intn(50) == 0 { // such as earlier versions wrote
							must(t, c.PutLater([]byte(a.name+"k12"), []byte("true")))
						}
						if rng.Intn(100) == 0 { // reading in between
							readList(t, c, a.name)
						}
					}
					if abort {
						return stop
					}
					return nil
				})
				if abort {
					wantErr(t, err, stop)
				} else {
					must(t, err)
					for _, a := range adds {
						want[a.name][a.n] = true
					}
				}
				if round%30 == 29 {
					must(t, db.Close())
					db = openMem(t, fs, o)
				}
				must(t, db.View(func(tx *Tx) error {
					c, err := tx.Collection("c")
					must(t, err)
					for _, name := range names {
						var all []uint64
						for n := range want[name] {
							all = append(all, n)
						}
						slices.Sort(all)
						if got := readList(t, c, name); !slices.Equal(got, all) {
							t.Fatalf("round %d: list %q has %d numbers, want %d", round, name, len(got), len(all))
						}
					}
					return nil
				}))
				check(t, db)
			}
			must(t, db.Close())
		})
	}
}

func TestDamagedBlocks(t *testing.T) {
	for _, c := range []struct{ rest, val []byte }{
		{nil, nil}, {[]byte{2, 1}, nil}, {[]byte{9, 1, 1, 1, 1, 1, 1, 1, 1, 1}, nil}, {[]byte{1, 5}, []byte{0}},
		{[]byte{1, 5}, []byte{0x80}}, {appendNumber(nil, math.MaxUint64), []byte{1}},
	} {
		if _, err := AppendBlock(nil, c.rest, c.val); err == nil {
			t.Fatalf("%x with %x was accepted", c.rest, c.val)
		}
	}
}

// A collection used earlier in a transaction can be dropped and made again in it.
func TestReopenDropped(t *testing.T) {
	db := openMem(t, vfs.NewMem(), Options{})
	must(t, db.Update(func(tx *Tx) error {
		c, err := tx.CreateCollection("c")
		must(t, err)
		must(t, c.Put([]byte("a"), nil))
		_, err = tx.Collection("c")
		must(t, err)
		must(t, tx.DropCollection("c"))
		_, err = tx.Collection("c")
		wantErr(t, err, ErrNoCollection)
		_, err = tx.CreateCollection("c")
		must(t, err)
		c, err = tx.Collection("c")
		must(t, err)
		_, err = c.Get([]byte("a"))
		wantErr(t, err, ErrNotFound)
		return nil
	}))
	must(t, db.Close())
}
