package simd

// Every 64-bit ARM processor has NEON.
const (
	fast  = true
	block = 16
)

// n must be a multiple of block, and not 0.
//
//go:noescape
func dot(a, b *float32, n int) float32

//go:noescape
func distance(a, b *float32, n int) float32
