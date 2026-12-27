package aurex

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

func TestBeginConcurrent(t *testing.T) {
	e := setup(t)
	e.has(`CREATE COLLECTION acc WITH SCHEMA { id: INT PRIMARY KEY, n: INT }; INSERT INTO acc {id: 1, n: 10}, {id: 2, n: 20}`)
	a, b := e.session("user", false), e.session("user", false)
	do(t, a, `BEGIN CONCURRENT; UPDATE acc SET n = 11 WHERE id = 1`)
	do(t, b, `UPDATE acc SET n = 21 WHERE id = 2; REMEMBER x.y = 1`) // does not wait
	contains(t, "", do(t, a, `FIND n IN acc`), []string{"11\n20", "!21"})
	contains(t, "", do(t, b, `FIND n IN acc`), []string{"10\n21", "!11"})
	fails(t, a, `COMMIT`, "others changed what this transaction depends on")
	contains(t, "", do(t, b, `FIND n IN acc`), []string{"10\n21"})
	if a.InTransaction() {
		t.Error("still in a transaction")
	}
	// Changes to what it did not look at do not matter.
	do(t, a, `BEGIN CONCURRENT; UPDATE acc SET n = 11 WHERE id = 1; FIND n IN acc WHERE id = 1`)
	do(t, b, `UPDATE acc SET n = 22 WHERE id = 2`)
	do(t, a, `COMMIT`)
	contains(t, "", do(t, b, `FIND n IN acc`), []string{"11\n22"})
	// One that only read saw one moment.
	do(t, a, `BEGIN CONCURRENT; FIND n IN acc`)
	do(t, b, `UPDATE acc SET n = 0 ALL`)
	contains(t, "", do(t, a, `FIND n IN acc; COMMIT`), []string{"11\n22", "committed"})

	// Claims keep the names they were given, and can be used by them.
	do(t, a, `BEGIN CONCURRENT`)
	first := do(t, a, `REMEMBER s.a = "one" EVIDENCE "e"`)
	id := strings.TrimSuffix(strings.Fields(first)[1], ":")
	other := strings.TrimSuffix(strings.Fields(do(t, b, `REMEMBER s.b = "two"`))[1], ":")
	if id == other {
		t.Fatal("two claims are called", id)
	}
	do(t, a, `REMEMBER s.c = "three" DERIVED FROM `+id+`; ASSIGN TASK "job" TO user; COMMIT`)
	contains(t, "", do(t, b, `WHY `+id+`; RECALL s; HISTORY `+id+`; RECALL s AS OF `+id), []string{"one", "two", "three"})
	e.has(`INSPECT DATABASE`, "intact")
	// A rollback, or an error, leaves nothing.
	do(t, a, `BEGIN CONCURRENT; REMEMBER gone.a = 1; USE BRANCH main; ROLLBACK`)
	fails(t, a, `BEGIN CONCURRENT; REMEMBER gone.b = 1; FIND x IN nothing`, "rolled back")
	e.has(`RECALL gone`, "!gone.")
	// It works beside a session that holds everybody else up, until COMMIT.
	do(t, b, `BEGIN; REMEMBER slow.a = 1`)
	do(t, a, `BEGIN CONCURRENT; REMEMBER quick.a = 1; RECALL quick`)
	done := make(chan error)
	go func() { _, err := a.Exec(`COMMIT`); done <- err }()
	select {
	case <-done:
		t.Error("did not wait for the other to end")
	case <-time.After(20 * time.Millisecond):
	}
	do(t, b, `COMMIT`)
	if err := <-done; err != nil {
		t.Error(err)
	}
	// Creating collections, and what cannot be repeated.
	do(t, a, `BEGIN CONCURRENT; CREATE COLLECTION q WITH SCHEMA { id: INT PRIMARY KEY }; INSERT INTO q {id: 1}; EXPLAIN ANALYZE FIND RECORDS IN q; INSPECT ROUTER`)
	do(t, b, `INSERT INTO acc {id: 9}`)
	do(t, a, `COMMIT; FIND RECORDS IN q`)
	fails(t, a, `BEGIN CONCURRENT; CREATE TOKEN FOR user`, "different token")
	fails(t, a, `BEGIN CONCURRENT; EMBED WITH "m"`, "inside BEGIN")
	e.has(`INSPECT DATABASE`, "intact")
}

// Failed statements do not use up numbers, unless somebody took one meanwhile.
func TestNumbersAreGivenBack(t *testing.T) {
	e := setup(t)
	e.has(`REMEMBER a.a = 1`, "k1:")
	e.fails(`BEGIN; REMEMBER a.b = 1; REMEMBER a.c = 1; FIND x IN nothing`, "rolled back")
	e.has(`REMEMBER a.d = 1`, "k2:")
	s := e.session("user", false)
	contains(t, "", do(t, s, `BEGIN CONCURRENT; REMEMBER a.e = 1`), []string{"k3:"})
	e.has(`REMEMBER a.f = 1`, "k4:")
	do(t, s, `COMMIT`)
	e.has(`RECALL a`, "k3 ", "k4 ")
	e.has(`REMEMBER a.g = 1`, "k6:")
}

// Transactions at once give what some order one after another would.
func TestConcurrentTransactionsAreSerial(t *testing.T) {
	db, err := Open("/db", Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const accounts, workers, each = 12, 8, 40
	session := func() *Session {
		s, err := db.Session("user", false)
		if err != nil {
			t.Error(err)
		}
		return s
	}
	main := session()
	do(t, main, `CREATE COLLECTION acc WITH SCHEMA { id: INT PRIMARY KEY, n: INT }; CREATE COLLECTION log WITH SCHEMA { id: TEXT PRIMARY KEY, a: INT REFERENCES acc, moved: INT }; CREATE INDEX byn ON acc (n)`)
	for i := range accounts {
		do(t, main, fmt.Sprintf(`INSERT INTO acc {id: %d, n: 100}`, i))
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	conflicts := 0
	for w := range workers {
		wg.Go(func() {
			s := session()
			defer s.Close()
			rng := rand.New(rand.NewSource(int64(w)))
			for i := range each {
				for {
					err := func() error {
						from, to := rng.Intn(accounts), rng.Intn(accounts)
						if from == to {
							to = (to + 1) % accounts
						}
						rs, err := s.Exec(fmt.Sprintf(`BEGIN CONCURRENT; FIND n IN acc WHERE id = %d; FIND n IN acc WHERE id = %d; FIND SUM(n) IN acc WHERE id IN (%[1]d, %[2]d)`, from, to))
						if err != nil {
							return err
						}
						a, b := rs[1].Rows[0][0].(int64), rs[2].Rows[0][0].(int64)
						move := min(a, int64(rng.Intn(60)))
						_, err = s.Exec(fmt.Sprintf(`UPDATE acc SET n = %d WHERE id = %d; UPDATE acc SET n = %d WHERE id = %d; INSERT INTO log {id: "%d/%d", a: %[2]d, moved: %d}; REMEMBER acc%[2]d.moved HAS "%[5]d/%[6]d"; COMMIT`,
							a-move, from, b+move, to, w, i, move))
						return err
					}()
					if err == nil {
						break
					}
					if !errors.Is(err, ErrConflict) {
						t.Error(err)
						return
					}
					mu.Lock()
					conflicts++
					mu.Unlock()
				}
			}
		})
	}
	wg.Go(func() { // everyone always sees the same total
		s := session()
		defer s.Close()
		for range 200 {
			if out, err := s.Exec(`FIND SUM(n) IN acc`); err != nil || !strings.Contains(text(out), "1200") {
				t.Error(err, text(out))
				return
			}
		}
	})
	wg.Wait()
	out := do(t, main, fmt.Sprintf(`FIND SUM(n) IN acc; FIND COUNT(*) IN log; INSPECT DATABASE; FIND id IN acc WHERE n < 0; RECALL * INCLUDE ALL LIMIT 1000`))
	contains(t, "", out, []string{"1200", fmt.Sprint(workers * each), "intact", fmt.Sprintf("%d claims", workers*each)})
	t.Log(conflicts, "conflicts")
	if conflicts == 0 {
		t.Error("nothing ever conflicted")
	}

	// Write skew: each may leave only if the other stays.
	for range 30 {
		do(t, main, `UPDATE acc SET n = 1 ALL`)
		var leave sync.WaitGroup
		for i := range 2 {
			leave.Go(func() {
				s := session()
				defer s.Close()
				rs, err := s.Exec(`BEGIN CONCURRENT; FIND COUNT(*) IN acc WHERE id IN (0, 1) AND n = 1`)
				if err == nil && rs[1].Rows[0][0].(int64) == 2 {
					_, err = s.Exec(fmt.Sprintf(`UPDATE acc SET n = 0 WHERE id = %d; COMMIT`, i))
				}
				if err != nil && !errors.Is(err, ErrConflict) {
					t.Error(err)
				}
			})
		}
		leave.Wait()
		contains(t, "", do(t, main, `FIND SUM(n) IN acc WHERE id IN (0, 1)`), []string{"1\n"})
	}
}

func BenchmarkTransactionsAtOnce(b *testing.B) {
	for _, begin := range []string{"BEGIN", "BEGIN CONCURRENT"} {
		b.Run(begin, func(b *testing.B) {
			db, err := Open(b.TempDir(), Options{})
			if err != nil {
				b.Fatal(err)
			}
			defer db.Close()
			s, _ := db.Session("user", false)
			do(b, s, `CREATE COLLECTION t WITH SCHEMA { id: INT PRIMARY KEY, w: INT }`)
			b.ResetTimer()
			var wg sync.WaitGroup
			for w := range 50 {
				wg.Go(func() {
					s, _ := db.Session("user", false)
					defer s.Close()
					for i := w; i < b.N; i += 50 {
						for _, q := range []string{begin, fmt.Sprintf(`FIND COUNT(*) IN t WHERE id = %d`, i), fmt.Sprintf(`INSERT INTO t {id: %d, w: %d}`, i, w), "COMMIT"} {
							if _, err := s.Exec(q); err != nil {
								b.Error(err)
								return
							}
						}
					}
				})
			}
			wg.Wait()
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "tx/s")
		})
	}
}
