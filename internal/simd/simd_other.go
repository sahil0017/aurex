//go:build !arm64 && !amd64

package simd

const (
	fast  = false
	block = 1
)

func dot(a, b *float32, n int) float32      { panic("not on this processor") }
func distance(a, b *float32, n int) float32 { panic("not on this processor") }
