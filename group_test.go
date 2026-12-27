package aurex

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
)

// queue starts the calls while a transaction blocks the writer, so that all but
// the first are committed together.
func queue(t *testing.T, e *env, fns []func()) {
	t.Helper()
	tx, err := e.db.eng.Begin(true)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Go(fn)
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Microsecond) {
			e.db.writes.mu.Lock()
			n := len(e.db.writes.waiting)
			e.db.writes.mu.Unlock()
			if n == i && (i > 0 || len(e.db.writes.lead) == 1) { // the leader took the first
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("call %d: %d waiting", i, n)
			}
		}
	}
	tx.Rollback()
	wg.Wait()
}

func TestStatementsShareCommits(t *testing.T) {
	e := setup(t)
	e.db.now = time.Now
	e.has(`ASSIGN TASK "a" TO user`, "t1")
	before := e.db.writes.commits
	const n = 40
	ss := make([]*Session, n)
	errs := make([]error, n)
	out := make([]string, n)
	fns := make([]func(), n)
	for i := range n {
		ss[i] = e.session("user", false)
		q := fmt.Sprintf(`REMEMBER s%d.v = %d`, i, i)
		switch {
		case i == 20:
			q = `RESUME t1`
		case i%10 == 5:
			q = `REVISE k999 TO 1`
		case i == 31 || i == 32:
			q = `BRANCH same`
		}
		fns[i] = func() {
			var rs []*Result
			rs, errs[i] = ss[i].Exec(q)
			out[i] = text(rs)
		}
	}
	queue(t, e, fns)
	for i, err := range errs {
		switch {
		case i%10 == 5:
			if err == nil || !strings.Contains(err.Error(), "k999 does not exist") {
				t.Errorf("%d: got %v, want its own error", i, err)
			}
		case i == 31 || i == 32: // one of the two
		case err != nil:
			t.Errorf("%d: %v", i, err)
		case i != 20:
			if want := fmt.Sprintf("s%d.v = %d", i, i); !strings.Contains(out[i], want) {
				t.Errorf("%d: got the wrong result %q", i, out[i])
			}
			e.has(fmt.Sprintf(`RECALL s%d`, i), "1 claim")
		}
	}
	if (errs[31] == nil) == (errs[32] == nil) {
		t.Errorf("creating one branch twice: %v; %v", errs[31], errs[32])
	}
	for i := 31; i <= 32; i++ {
		if want := map[bool]string{true: "same", false: "main"}[errs[i] == nil]; ss[i].Branch() != want {
			t.Errorf("session %d is on %s, want %s", i, ss[i].Branch(), want)
		}
	}
	// The statement was run several times, but the task was resumed once.
	do(t, ss[20], `CHECKPOINT t1 STATE "x"`)
	if got := ss[20].st.epochs["t1"]; got != 1 {
		t.Errorf("epoch %d, want 1", got)
	}
	// One for the first, one group retried for each of 5 failures, 5 alone.
	if got := e.db.writes.commits - before; got > 13 {
		t.Errorf("%d transactions for %d statements", got, n)
	}
	e.has(`INSPECT DATABASE`, "intact")
}

func TestGroupKeepsPanicsApart(t *testing.T) {
	e := setup(t)
	put := func(name string) func(*engine.Tx) error {
		return func(tx *engine.Tx) error { _, err := tx.CreateCollection(name); return err }
	}
	var errs [3]error
	var caught any
	queue(t, e, []func(){
		func() { errs[0] = e.db.writes.update(put("a")) },
		func() { errs[1] = e.db.writes.update(put("b")) },
		func() {
			defer func() { caught = recover() }()
			e.db.writes.update(func(tx *engine.Tx) error { put("half")(tx); panic("boom") })
		},
		func() { errs[2] = e.db.writes.update(put("c")) },
	})
	if caught != "boom" || errors.Join(errs[:]...) != nil {
		t.Fatalf("caught %v, errors %v", caught, errs)
	}
	err := e.db.eng.View(func(tx *engine.Tx) error {
		for _, n := range []string{"a", "b", "c"} {
			if _, err := tx.Collection(n); err != nil {
				return err
			}
		}
		if _, err := tx.Collection("half"); err == nil {
			return errors.New("the panicking call was saved")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A leader returns once its own call is saved, even if work keeps arriving. Here
// every call queues another before it ends, so the queue is never empty.
func TestGroupLeaderReturns(t *testing.T) {
	e := setup(t)
	g := e.db.writes
	returned := make(chan struct{})
	var wg sync.WaitGroup
	var chain func(n int) func(*engine.Tx) error
	chain = func(n int) func(*engine.Tx) error {
		return func(*engine.Tx) error {
			if n == 3 {
				select {
				case <-returned:
				case <-time.After(2 * time.Second):
					t.Error("the first caller is still working for others")
				}
				return nil
			}
			wg.Go(func() { g.update(chain(n + 1)) })
			for {
				g.mu.Lock()
				waiting := len(g.waiting)
				g.mu.Unlock()
				if waiting > 0 {
					return nil
				}
				time.Sleep(50 * time.Microsecond)
			}
		}
	}
	if err := g.update(chain(0)); err != nil {
		t.Fatal(err)
	}
	close(returned)
	wg.Wait()
}

func BenchmarkAgents(b *testing.B) {
	for _, agents := range []int{1, 10, 100} {
		b.Run(fmt.Sprint(agents), func(b *testing.B) {
			db, err := Open(b.TempDir(), Options{})
			if err != nil {
				b.Fatal(err)
			}
			defer db.Close()
			var wg sync.WaitGroup
			work := make(chan int)
			for range agents {
				s, err := db.Session("user", false)
				if err != nil {
					b.Fatal(err)
				}
				wg.Go(func() {
					for i := range work {
						if _, err := s.Exec(fmt.Sprintf(`REMEMBER s%d.v = %d`, i, i)); err != nil {
							b.Error(err)
						}
					}
				})
			}
			b.ResetTimer()
			for i := range b.N {
				work <- i
			}
			close(work)
			wg.Wait()
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "writes/s")
		})
	}
}
