package engine

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// BenchmarkBigTransaction updates 500,000 records at once, and reports the most memory in
// use meanwhile.
func BenchmarkBigTransaction(b *testing.B) {
	const n = 500_000
	db, err := Open(b.TempDir(), Options{})
	must(b, err)
	defer db.Close()
	val := make([]byte, 200)
	key := func(i int) []byte { return fmt.Appendf(nil, "%010d", i*7919%n) }
	for from := 0; from < n; from += 10_000 {
		must(b, db.Update(func(tx *Tx) error {
			c, err := tx.Collection("c")
			if err != nil {
				if c, err = tx.CreateCollection("c"); err != nil {
					return err
				}
			}
			for i := from; i < from+10_000; i++ {
				if err := c.Put(key(i), val); err != nil {
					return err
				}
			}
			return nil
		}))
	}
	round := 0
	for name, order := range map[string]func(i int) []byte{
		"scattered": key,
		"in-order":  func(i int) []byte { return fmt.Appendf(nil, "%010d", i) },
	} {
		b.Run(name, func(b *testing.B) {
			for ; b.Loop(); round++ {
				runtime.GC()
				var most atomic.Uint64
				stop, done := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(done)
					for {
						select {
						case <-stop:
							return
						case <-time.After(20 * time.Millisecond):
							var m runtime.MemStats
							runtime.ReadMemStats(&m)
							most.Store(max(most.Load(), m.HeapInuse))
						}
					}
				}()
				val[0] = byte(round + 1)
				must(b, db.Update(func(tx *Tx) error {
					c, err := tx.Collection("c")
					if err != nil {
						return err
					}
					for i := range n {
						if err := c.Update(order(i), val); err != nil {
							return err
						}
					}
					return nil
				}))
				close(stop)
				<-done
				b.ReportMetric(float64(most.Load())/(1<<20), "peak-MB")
			}
		})
	}
}
