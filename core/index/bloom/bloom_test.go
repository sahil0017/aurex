package bloom

import (
	"fmt"
	"testing"
)

func TestBloomFilterAccuracyAndCodec(t *testing.T) {
	const n = 50_000
	f := New(n, 0.01)

	for i := range n {
		f.Add(fmt.Appendf(nil, "key-%08d", i))
	}

	// Zero false negatives.
	for i := range n {
		if !f.MayContain(fmt.Appendf(nil, "key-%08d", i)) {
			t.Fatalf("false negative for key-%08d", i)
		}
	}

	// Round-trip encode/decode.
	raw := f.Encode()
	dec, err := Decode(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	// False positive rate should be well under 2% for target 1%.
	fp := 0
	const probes = 50_000
	for i := n; i < n+probes; i++ {
		if dec.MayContain(fmt.Appendf(nil, "key-%08d", i)) {
			fp++
		}
	}
	rate := float64(fp) / float64(probes)
	if rate > 0.02 {
		t.Fatalf("false positive rate %.4f exceeds 0.02", rate)
	}
}

func BenchmarkBloomMayContain(b *testing.B) {
	f := New(100_000, 0.01)
	key := []byte("benchmark-key-00001")
	f.Add(key)
	miss := []byte("benchmark-miss-99999")
	b.ResetTimer()
	for b.Loop() {
		_ = f.MayContain(miss)
	}
}
