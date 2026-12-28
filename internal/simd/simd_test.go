package simd

import (
	"fmt"
	"math"
	"math/rand"
	"testing"
)

// Every length and alignment gives what adding up exactly does, and nothing past the end
// is read.
func TestAgainstPlainSums(t *testing.T) {
	t.Log("fast:", fast)
	r := rand.New(rand.NewSource(1))
	for n := range 200 {
		for shift := range 5 {
			a, b := make([]float32, shift+n+40), make([]float32, shift+n+41)
			for i := range a {
				a[i], b[i] = float32(math.NaN()), float32(math.NaN())
			}
			var dot, dist, size float64
			x, y := a[shift:][:n], b[shift+1:][:n]
			for i := range n {
				x[i], y[i] = float32(r.NormFloat64()), float32(r.NormFloat64())
				p, d := float64(x[i])*float64(y[i]), float64(x[i])-float64(y[i])
				dot, dist, size = dot+p, dist+d*d, size+math.Abs(p)+d*d
			}
			slack := 1e-6 * (1 + size)
			if got := float64(Dot(x, y)); !(math.Abs(got-dot) <= slack) {
				t.Fatalf("Dot of %d is %v, not %v", n, got, dot)
			}
			if got := float64(Distance(x, y)); !(math.Abs(got-dist) <= slack) {
				t.Fatalf("Distance of %d is %v, not %v", n, got, dist)
			}
		}
	}
}

// Each place counts once, so none is skipped or taken twice.
func TestEveryPlaceCounts(t *testing.T) {
	const n = 131
	for i := range n {
		a, b := make([]float32, n), make([]float32, n)
		a[i], b[i] = 3, 5
		if d, e := Dot(a, b), Distance(a, b); d != 15 || e != 4 {
			t.Fatalf("place %d gives %v and %v", i, d, e)
		}
	}
}

func TestShorterSecondVector(t *testing.T) {
	for _, f := range []func(a, b []float32) float32{Dot, Distance} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("read past the end")
				}
			}()
			f(make([]float32, 64), make([]float32, 32))
		}()
	}
}

var sink float32

func Benchmark(b *testing.B) {
	for _, n := range []int{384, 768, 1536} {
		x, y := make([]float32, n), make([]float32, n)
		for i := range n {
			x[i], y[i] = rand.Float32(), rand.Float32()
		}
		for name, f := range map[string]func(a, b []float32) float32{
			"Dot": Dot, "DotPlain": dotPlain, "Distance": Distance, "DistancePlain": distancePlain,
		} {
			b.Run(fmt.Sprint(name, "/", n), func(b *testing.B) {
				for b.Loop() {
					sink = f(x, y)
				}
			})
		}
	}
}
