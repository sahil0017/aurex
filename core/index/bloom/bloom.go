// Package bloom implements a compact, serializable Bloom filter using
// Kirsch-Mitzenmacher double hashing (two independent 64-bit hashes generate k
// probe positions). It is designed for SSTables and negative-lookup skipping.
package bloom

import (
	"encoding/binary"
	"errors"
	"math"
)

var ErrCorrupt = errors.New("bloom: corrupt filter encoding")

// Filter is a bit-array Bloom filter. Reads (MayContain) are safe for
// concurrent use once building (Add) is complete.
type Filter struct {
	bits []byte
	m    uint64 // total bits (always len(bits)*8)
	k    uint8  // number of hash probes
}

// New creates a Bloom filter sized for n expected items at false-positive rate
// fpRate (e.g. 0.01 for 1%).
func New(n int, fpRate float64) *Filter {
	if n < 1 {
		n = 1
	}
	if fpRate <= 0 || fpRate >= 1 {
		fpRate = 0.01
	}
	// m = -n * ln(p) / (ln(2)^2)
	mFloat := -float64(n) * math.Log(fpRate) / (math.Ln2 * math.Ln2)
	bytes := int(math.Ceil(mFloat / 8.0))
	if bytes < 8 {
		bytes = 8
	}
	m := uint64(bytes) * 8
	// k = (m / n) * ln(2)
	kFloat := math.Round((float64(m) / float64(n)) * math.Ln2)
	k := uint8(max(1, min(30, int(kFloat))))
	return &Filter{
		bits: make([]byte, bytes),
		m:    m,
		k:    k,
	}
}

// Add inserts key into the filter.
func (f *Filter) Add(key []byte) {
	h1, h2 := hashPair(key)
	for i := range uint64(f.k) {
		pos := (h1 + i*h2) % f.m
		f.bits[pos>>3] |= 1 << (pos & 7)
	}
}

// MayContain reports whether key might be in the set. False negatives are
// impossible; false positives occur at approximately the configured rate.
func (f *Filter) MayContain(key []byte) bool {
	if f == nil || f.m == 0 {
		return true
	}
	h1, h2 := hashPair(key)
	for i := range uint64(f.k) {
		pos := (h1 + i*h2) % f.m
		if f.bits[pos>>3]&(1<<(pos&7)) == 0 {
			return false
		}
	}
	return true
}

// Encode serializes the filter as: u8 k | u32 byteLen | bits.
func (f *Filter) Encode() []byte {
	out := make([]byte, 5+len(f.bits))
	out[0] = f.k
	binary.LittleEndian.PutUint32(out[1:5], uint32(len(f.bits)))
	copy(out[5:], f.bits)
	return out
}

// Decode restores a filter previously produced by Encode.
func Decode(b []byte) (*Filter, error) {
	if len(b) < 5 {
		return nil, ErrCorrupt
	}
	k := b[0]
	n := int(binary.LittleEndian.Uint32(b[1:5]))
	if k == 0 || n == 0 || len(b) != 5+n {
		return nil, ErrCorrupt
	}
	bits := make([]byte, n)
	copy(bits, b[5:])
	return &Filter{bits: bits, m: uint64(n) * 8, k: k}, nil
}

// hashPair computes two independent 64-bit hashes (FNV-1a + SplitMix64 mixer)
// with zero heap allocations.
func hashPair(b []byte) (uint64, uint64) {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h1 uint64 = offset64
	for _, c := range b {
		h1 ^= uint64(c)
		h1 *= prime64
	}
	// Derive second independent hash via SplitMix64 avalanche on h1 mixed with length.
	h2 := h1 ^ (uint64(len(b)) * 0x9e3779b97f4a7c15)
	h2 ^= h2 >> 30
	h2 *= 0xbf58476d1ce4e5b9
	h2 ^= h2 >> 27
	h2 *= 0x94d049bb133111eb
	h2 ^= h2 >> 31
	if h2 == 0 {
		h2 = 0x517cc1b727220a95
	}
	return h1, h2
}
