package simd

const block = 32

// fast is whether the processor has AVX2 and FMA, and the system keeps their registers.
var fast = detect()

func detect() bool {
	const fma, osxsave, avx, avx2 = 1 << 12, 1 << 27, 1 << 28, 1 << 5
	most, _, _, _ := cpuid(0, 0)
	if most < 7 {
		return false
	}
	_, _, c, _ := cpuid(1, 0)
	if c&fma == 0 || c&osxsave == 0 || c&avx == 0 || xgetbv()&6 != 6 {
		return false
	}
	_, b, _, _ := cpuid(7, 0)
	return b&avx2 != 0
}

func cpuid(leaf, sub uint32) (a, b, c, d uint32)

func xgetbv() uint32

// n must be a multiple of block, and not 0.
//
//go:noescape
func dot(a, b *float32, n int) float32

//go:noescape
func distance(a, b *float32, n int) float32
