// Package simd compares vectors several numbers at a time, with NEON on ARM and with AVX2
// on Intel and AMD processors that have it.
//
// Sums are taken in a different order from one number at a time, so the last digits may
// differ between processors, as they do for any sum of float32.
package simd

// Dot is the sum of the products of a and b, which must be at least as long as a.
func Dot(a, b []float32) float32 {
	b = b[:len(a)]
	n := 0
	var s float32
	if fast {
		if n = len(a) &^ (block - 1); n > 0 {
			s = dot(&a[0], &b[0], n)
		}
	}
	return s + dotPlain(a[n:], b[n:])
}

// Distance is the sum of the squares of the differences between a and b, which must be
// at least as long as a.
func Distance(a, b []float32) float32 {
	b = b[:len(a)]
	n := 0
	var s float32
	if fast {
		if n = len(a) &^ (block - 1); n > 0 {
			s = distance(&a[0], &b[0], n)
		}
	}
	return s + distancePlain(a[n:], b[n:])
}

func dotPlain(a, b []float32) float32 {
	b = b[:len(a)]
	var s, t, u, v float32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		s += a[i] * b[i]
		t += a[i+1] * b[i+1]
		u += a[i+2] * b[i+2]
		v += a[i+3] * b[i+3]
	}
	for ; i < len(a); i++ {
		s += a[i] * b[i]
	}
	return s + t + u + v
}

func distancePlain(a, b []float32) float32 {
	b = b[:len(a)]
	var s float32
	for i, x := range a {
		d := x - b[i]
		s += d * d
	}
	return s
}
