package kv

import (
	"math"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// Keys of claims can be read back, are in the order of the claims' numbers, and start with
// ClaimKey only for that claim.
func TestStoreKey(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	numbers := []uint64{0, 1, 7, 8, 9, 10, 255, 256, 65535, 65536, 1 << 32, math.MaxUint64}
	for range 200 {
		numbers = append(numbers, r.Uint64()>>r.Intn(64))
	}
	type entry struct{ id, key string }
	var all []entry
	for _, n := range numbers {
		id := ClaimID(n)
		for _, branch := range []string{"main", "b", "a branch", "\x01", "\x08x"} {
			for _, seq := range []uint64{n, n + 1, 0, math.MaxUint64} {
				k := StoreKey(id, branch, seq)
				i, b, s, err := ParseStoreKey([]byte(k))
				if err != nil || i != id || b != branch || s != seq {
					t.Fatalf("%q from %s %q %d became %s %q %d: %v", k, id, branch, seq, i, b, s, err)
				}
				all = append(all, entry{id, k})
			}
		}
	}
	slices.SortFunc(all, func(a, b entry) int { return strings.Compare(a.key, b.key) })
	if !slices.IsSortedFunc(all, func(a, b entry) int { return CompareClaims(a.id, b.id) }) {
		t.Fatal("not in the order of the claims")
	}
	for _, n := range numbers[:60] {
		for _, e := range all {
			if id := ClaimID(n); strings.HasPrefix(e.key, ClaimKey(id)) != (e.id == id) {
				t.Fatalf("%q and %s", e.key, id)
			}
		}
	}
	if len(StoreKey("k5499", "main", 5499)) != 3 {
		t.Fatal("the usual key is not short")
	}
	for _, bad := range []string{"", "\x02a", "\x00", "\x01\x05b", "\x01\x05b\x00", "\x01\x05b\x00!", "\x09aaaaaaaaaa", "k5"} {
		if _, _, _, err := ParseStoreKey([]byte(bad)); err == nil {
			t.Fatalf("%q was read", bad)
		}
	}
}
