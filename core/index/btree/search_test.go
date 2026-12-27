package btree

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

// Keys that share long beginnings, end early, and differ only by zeros at the end are
// the hard cases for comparing eight bytes at a time.
func hardKey(r *rand.Rand) []byte {
	k := bytes.Repeat([]byte{"\x00a\xff"[r.IntN(3)]}, r.IntN(20)+1)
	if r.IntN(3) > 0 {
		k[r.IntN(len(k))] = byte(r.IntN(3))
	}
	if r.IntN(3) == 0 {
		k = append([]byte("commonstart"), k...)
	}
	return k
}

// Every way to write and read agrees with a sorted list.
func TestSearchAndSortedWrites(t *testing.T) {
	for seed := range uint64(60) {
		r := rand.New(rand.NewPCG(seed, 1))
		tr, err := Create(newMemPager(4096))
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for round := range 12 {
			batch := map[string]string{}
			for range r.IntN(120) {
				size := r.IntN(80)
				if r.IntN(40) == 0 {
					size = 900 + r.IntN(300) // around the size that is stored apart
				}
				batch[string(hardKey(r))] = fmt.Sprintf("%d:%0*d", round, size, 0)
			}
			var keys []string
			for k, v := range batch {
				keys = append(keys, k)
				m[k] = v
			}
			slices.Sort(keys)
			if err := tr.PutSorted(len(keys), func(i int) (k, v []byte) { return []byte(keys[i]), []byte(batch[keys[i]]) }); err != nil {
				t.Fatal(err)
			}
			for range r.IntN(20) {
				k := hardKey(r)
				if found, err := tr.Delete(k); err != nil || found != (m[string(k)] != "") {
					t.Fatalf("deleting %q: %v %v", k, found, err)
				}
				delete(m, string(k))
			}
		}
		var all []string
		for k := range m {
			all = append(all, k)
		}
		slices.Sort(all)
		for range 300 {
			lo, hi := string(hardKey(r)), string(hardKey(r))
			if v, ok, err := tr.Look([]byte(lo)); err != nil || ok != (m[lo] != "") || ok && string(v) != m[lo] {
				t.Fatalf("Look(%q) = %.20q %v %v", lo, v, ok, err)
			}
			var got, want []string
			for _, k := range all {
				if k >= lo && k < hi {
					want = append(want, k)
				}
			}
			if err := tr.ScanRange([]byte(lo), []byte(hi), func(k, v []byte) error {
				got = append(got, string(k))
				if m[string(k)] != string(v) {
					t.Fatalf("wrong value for %q", k)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			at, val, next, err := tr.Around([]byte(lo))
			if err != nil {
				t.Fatal(err)
			}
			i, found := slices.BinarySearch(all, lo)
			if found {
				i++
			}
			var before, after string
			if i > 0 {
				before = all[i-1]
			}
			if i < len(all) {
				after = all[i]
			}
			if string(at) != before || string(val) != m[before] || string(next) != after {
				t.Fatalf("Around(%q) = %q %q, want %q %q", lo, at, next, before, after)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("from %q to %q: got %d keys, want %d", lo, hi, len(got), len(want))
			}
		}
	}
}

// Keys that arrive in order fill their pages, wherever in the tree they belong.
func TestPagesFill(t *testing.T) {
	for _, batch := range []int{1, 100} {
		pg := newMemPager(4096)
		tr, err := Create(pg)
		if err != nil {
			t.Fatal(err)
		}
		used := 0
		put := func(from, to int, prefix string) {
			for i := from; i < to; i += batch {
				if err := tr.PutSorted(batch, func(j int) (k, v []byte) {
					return fmt.Appendf(nil, "%s%06d", prefix, i+j), make([]byte, 40)
				}); err != nil {
					t.Fatal(err)
				}
				used += batch * (3 + len(prefix) + 6 + 40 + 4)
			}
		}
		put(0, 1000, "a")
		put(0, 1000, "z")
		put(0, 5000, "m")
		if full := used * 100 / (len(pg.pages) * 4056); full < 85 {
			t.Fatalf("pages are %d%% full", full)
		}
	}
}

// Estimates are exact for ranges within a page and close for larger ones, however the
// tree was filled.
func TestEstimate(t *testing.T) {
	for name, order := range map[string]func(r *rand.Rand, n int) []int{
		"in order": func(_ *rand.Rand, n int) []int {
			out := make([]int, n)
			for i := range out {
				out[i] = i
			}
			return out
		},
		"shuffled": func(r *rand.Rand, n int) []int { return r.Perm(n) },
	} {
		for _, n := range []int{0, 1, 50, 3000, 60_000} {
			r := rand.New(rand.NewPCG(uint64(n), 2))
			tr, err := Create(newMemPager(4096))
			if err != nil {
				t.Fatal(err)
			}
			key := func(i int) []byte { return fmt.Appendf(nil, "%08d", i) }
			for _, i := range order(r, n) {
				if err := tr.Put(key(i), []byte("a value of some length")); err != nil {
					t.Fatal(err)
				}
			}
			check := func(start, end []byte, want int) {
				t.Helper()
				got, err := tr.Estimate(start, end)
				if err != nil {
					t.Fatal(err)
				}
				if off := max(got-want, want-got); off > want/4+60 || got < 0 || n <= 50 && off > 0 {
					t.Errorf("%s, %d keys, %s to %s: estimated %d of %d", name, n, start, end, got, want)
				}
			}
			check(nil, nil, n)
			for range 200 {
				a, b := r.IntN(n+1), r.IntN(n+1)
				check(key(a), key(b), max(0, b-a))
				check(key(a), nil, n-a)
				check(nil, key(b), b)
				check(key(a), key(a+3), min(3, n-a))
			}
		}
	}
}
