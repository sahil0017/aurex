package router

import (
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/index/graph"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/internal/kv"
)

func open(t testing.TB, fs vfs.FS) *engine.DB {
	t.Helper()
	db, err := engine.Open("/db", engine.Options{FS: fs})
	if err == nil {
		err = db.Update(kv.Init)
	}
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func edges(ns []graph.TraceNode) (out []string) {
	for _, n := range ns {
		out = append(out, fmt.Sprint(n.Depth, n.EntityID, *n.Via))
	}
	return out
}

// checkGraph compares every route with a graph loaded for this transaction alone.
func checkGraph(rt *Router, tx *engine.Tx, r *rand.Rand, used map[string]int) error {
	plain, err := New(0).load(tx, 0)
	if err != nil {
		return err
	}
	from, to := fmt.Sprint("n", r.Intn(12)), fmt.Sprint("n", r.Intn(12))
	o := graph.TraceOptions{MaxDepth: r.Intn(5), Direction: graph.Outgoing, Limit: r.Intn(6), MinWeight: float32(r.Intn(3)) / 4}
	if r.Intn(4) == 0 {
		o.Direction = graph.Both
	}
	if r.Intn(3) == 0 {
		o.Relations = []string{"r1"}
	}
	got, route, err := rt.Trace(tx, from, o)
	if err != nil {
		return err
	}
	used[route]++
	if want := plain.Trace(from, o); !reflect.DeepEqual(edges(got), edges(want)) {
		return fmt.Errorf("trace %s %+v by %q gives\n%v\nnot\n%v", from, o, route, edges(got), edges(want))
	}
	path, route, err := rt.Path(tx, from, to)
	if err != nil {
		return err
	}
	if want := plain.ShortestPath(from, to); len(path) != len(want) {
		return fmt.Errorf("path %s to %s by %q has %d relations, not %d", from, to, route, len(path), len(want))
	}
	return nil
}

// checkVectors compares lookups with a plain read of the log.
func checkVectors(rt *Router, tx *engine.Tx) error {
	want := map[content][]float32{}
	err := kv.ScanBytes(tx, kv.Vectors, "", func(k string, b []byte) error {
		_, c, v, err := parseVector(k, b)
		want[c] = v
		return err
	})
	if err != nil {
		return err
	}
	e, err := rt.Embeddings(tx)
	if err != nil {
		return err
	}
	for id := range 6 {
		for text := range uint64(3) {
			c := content{fmt.Sprint("k", id), text}
			if got := e.Get(c.id, c.text); !reflect.DeepEqual(got, want[c]) {
				return fmt.Errorf("%v is %v, not %v", c, got, want[c])
			}
		}
	}
	return nil
}

// Whatever is in memory, a transaction sees the store as it stands for it: after
// changes, inside a transaction that is later rolled back, from an older snapshot,
// and after a restart.
func TestRoutesNeverChangeAnswers(t *testing.T) {
	used := map[string]int{}
	for seed := range int64(40) {
		r := rand.New(rand.NewSource(seed))
		fs := vfs.NewMem()
		db := open(t, fs)
		rt := New([]int{0, 100, 1 << 20}[seed%3])
		now := time.Unix(0, 0)
		var old []*engine.Tx
		check := func(tx *engine.Tx, when string) {
			t.Helper()
			if err := errors.Join(checkGraph(rt, tx, r, used), checkVectors(rt, tx)); err != nil {
				t.Fatalf("seed %d, %s: %v", seed, when, err)
			}
		}
		for i := range 60 {
			tx, err := db.Begin(true)
			if err != nil {
				t.Fatal(err)
			}
			for range 1 + r.Intn(3) {
				s, err := kv.Next(tx, now)
				if err != nil {
					t.Fatal(err)
				}
				a, b, rel := fmt.Sprint("n", r.Intn(12)), fmt.Sprint("n", r.Intn(12)), fmt.Sprint("r", r.Intn(3))
				switch r.Intn(4) {
				case 0:
					err = Disconnect(tx, a, b, rel)
					if errors.Is(err, engine.ErrNotFound) {
						err = nil
					}
				case 1, 2:
					err = Connect(tx, Relation{Src: a, Dst: b, Relation: rel, Weight: float32(1+r.Intn(4)) / 4})
				default:
					err = PutVector(tx, s.Seq, fmt.Sprint("k", r.Intn(6)), uint64(r.Intn(3)), []float32{r.Float32(), 1, r.Float32()})
				}
				if err != nil {
					t.Fatal(err)
				}
				if r.Intn(3) == 0 {
					check(tx, "inside a transaction")
				}
			}
			if r.Intn(3) == 0 {
				tx.Rollback()
			} else if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if r.Intn(3) > 0 {
				view, err := db.Begin(false)
				if err != nil {
					t.Fatal(err)
				}
				if r.Intn(2) == 0 {
					check(view, "after a change")
				}
				if r.Intn(4) == 0 {
					old = append(old, view)
				} else {
					view.Rollback()
				}
			}
			if len(old) > 0 && r.Intn(3) == 0 {
				check(old[r.Intn(len(old))], "from an old snapshot")
			}
			if i == 40 {
				for _, tx := range old {
					tx.Rollback()
				}
				old = nil
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				db, rt = open(t, fs), New(1<<20)
				if err := db.View(func(tx *engine.Tx) error { check(tx, "after a restart"); return nil }); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, tx := range old {
			tx.Rollback()
		}
		db.Close()
	}
	t.Log(used)
	if min(used[GraphMemory], used[GraphBuild], used[GraphWalk]) < 50 {
		t.Fatalf("some routes were hardly used: %v", used)
	}
}

// A trace that turns out to be long stops following stored relations.
func TestLongTraceLoadsGraph(t *testing.T) {
	db := open(t, vfs.NewMem())
	defer db.Close()
	err := db.Update(func(tx *engine.Tx) error {
		for i := range maxWalk + 1 {
			if err := Connect(tx, Relation{Src: "hub", Dst: fmt.Sprintf("n%04d", i), Relation: "r", Weight: 1}); err != nil {
				return err
			}
		}
		return Connect(tx, Relation{Src: "a", Dst: "b", Relation: "r", Weight: 1})
	})
	if err != nil {
		t.Fatal(err)
	}
	rt := New(0)
	_ = db.View(func(tx *engine.Tx) error {
		for i, want := range []struct {
			from, route string
			n           int
		}{{"a", GraphWalk, 1}, {"hub", GraphBuild, maxWalk + 1}, {"a", GraphMemory, 1}} {
			got, route, err := rt.Trace(tx, want.from, graph.TraceOptions{})
			if err != nil || route != want.route || len(got) != want.n {
				t.Errorf("%d: %d found by %q, %v", i, len(got), route, err)
			}
		}
		return nil
	})
}

func TestVectorErrors(t *testing.T) {
	db := open(t, vfs.NewMem())
	defer db.Close()
	err := db.Update(func(tx *engine.Tx) error {
		if err := PutVector(tx, 1, "k1", 1, []float32{3, 4}); err != nil {
			return err
		}
		inf := float32(1e38)
		for _, v := range [][]float32{{0, 0}, {1, 2, 3}, {inf * 10, 1}, {}} {
			if PutVector(tx, 2, "k2", 1, v) == nil {
				t.Errorf("accepted %v", v)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if s := Similarity([]float32{1, 0, 0, 0, 0}, []float32{.6, .8, 0, 0, 0}); s < .599 || s > .601 {
		t.Error(s)
	}
}
