package aurex

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

// connect makes c follow db. until waits for the copy to have everything.
func connect(t *testing.T, db *DB, c *Copy) (until func(), cut func()) {
	t.Helper()
	a, b := net.Pipe()
	var wg sync.WaitGroup
	got, ended := make(chan uint64, 100_000), make(chan error, 1)
	wg.Go(func() { db.Feed(a, a, "test", nil); a.Close() })
	wg.Go(func() { ended <- c.Follow(b, b, func(x engine.Batch) { got <- x.Tx }); b.Close() })
	last := uint64(0)
	until = func() {
		t.Helper()
		for late := time.After(20 * time.Second); last < db.eng.LastTx(); {
			select {
			case last = <-got:
			case err := <-ended:
				t.Fatal("following ended:", err)
			case <-late:
				t.Fatal("the copy does not catch up")
			}
		}
	}
	return until, func() {
		t.Helper()
		b.Close()
		wg.Wait()
		if err := <-ended; !errors.Is(err, engine.ErrFeedLost) {
			t.Error(err)
		}
	}
}

func answers(t *testing.T, db *DB, queries []string) []string {
	t.Helper()
	s, err := db.Session("user", false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out []string
	for _, q := range queries {
		rs, err := s.Exec(q)
		b, _ := json.Marshal(rs)
		out = append(out, fmt.Sprint(q, " -> ", string(b), " ", err))
	}
	return out
}

// Everything that is kept in memory between statements must follow what arrives.
var everything = []string{
	`RECALL *`, `RECALL s1`, `RECALL "word3"`, `RECALL * NEAR [1, 0.5, 0] LIMIT 5`, `TRACE FROM n1 DEPTH 3`, `INSPECT GRAPH`,
	`FIND RECORDS IN t WHERE n > 3`, `FIND RECORDS IN u`, `SELECT COUNT(*), SUM(n) FROM t`, `INSPECT COLLECTIONS`, `INSPECT AGENTS`,
	`INSPECT BRANCHES`, `INSPECT TENANTS`, `INSPECT TASKS`, `INSPECT DATABASE`, `USE TENANT acme; RECALL *; FIND RECORDS IN t`,
}

func change(rng *rand.Rand, i int) string {
	n := rng.Intn(6)
	return []string{
		fmt.Sprintf(`REMEMBER s%d.p%d = "word%d text" EMBEDDING [%d, %d, 1]`, n, i, rng.Intn(5), rng.Intn(9), rng.Intn(9)),
		fmt.Sprintf(`CONNECT n%d TO n%d AS knows WEIGHT 0.%d`, n, rng.Intn(6), 1+rng.Intn(8)),
		fmt.Sprintf(`DISCONNECT n%d FROM n%d AS knows`, n, rng.Intn(6)),
		fmt.Sprintf(`INSERT INTO t {id: %d, n: %d}`, i, n),
		fmt.Sprintf(`UPDATE t SET n = %d WHERE n = %d`, rng.Intn(9), n),
		fmt.Sprintf(`REMOVE FROM t WHERE n = %d`, n),
		`CREATE COLLECTION u WITH SCHEMA {id: INT PRIMARY KEY}`,
		`DROP COLLECTION u`,
		fmt.Sprintf(`ALTER COLLECTION t ADD x%d: INT`, i),
		fmt.Sprintf(`LIMIT AGENT bot TO %d STATEMENTS PER MINUTE`, 1000+i),
		fmt.Sprintf(`BRANCH b%d; REMEMBER s1.q%d = 1; USE BRANCH main`, i, i),
		fmt.Sprintf(`ASSIGN TASK "do %d" TO bot`, i),
		fmt.Sprintf(`USE TENANT acme; REMEMBER s%d.p%d = 1; INSERT INTO t {id: %d}; USE TENANT NONE`, n, i, i),
	}[rng.Intn(13)]
}

func TestCopyAnswersLikeTheOriginal(t *testing.T) {
	fs := vfs.NewMem()
	open := func(dir string) *DB {
		db, err := Open(dir, Options{Engine: engine.Options{FS: fs}})
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open("/db")
	run := func(q string, must bool) {
		t.Helper()
		s, err := db.Session("user", false)
		if err == nil {
			_, err = s.Exec(q)
			s.Close()
		}
		if err != nil && must {
			t.Fatal(q, err)
		}
	}
	run(`REGISTER AGENT bot; CREATE COLLECTION t WITH SCHEMA {id: INT PRIMARY KEY, n: INT}; CREATE TENANT acme;
		USE TENANT acme; CREATE COLLECTION t WITH SCHEMA {id: INT PRIMARY KEY}`, true)
	c, err := OpenCopy("/copy", Options{Engine: engine.Options{FS: vfs.NewMem(), CheckpointBytes: 100 << 10}})
	if err != nil {
		t.Fatal(err)
	}
	until, cut := connect(t, db, c)
	until()
	same := func(when string) {
		t.Helper()
		until()
		want, got := answers(t, db, everything), answers(t, c.DB(), everything)
		for i := range want {
			if !strings.HasSuffix(want[i], " <nil>") && !strings.Contains(want[i], "IN u") {
				t.Fatal(want[i])
			}
			if want[i] != got[i] {
				t.Fatalf("%s:\nthe original: %.600s\nthe copy:     %.600s", when, want[i], got[i])
			}
		}
	}
	rng := rand.New(rand.NewSource(1))
	i, worked := 0, 0
	some := func(n int) {
		for range n {
			s, _ := db.Session("user", false)
			if _, err := s.Exec(change(rng, i)); err == nil {
				worked++
			}
			s.Close()
			i++
		}
	}
	for round := range 30 {
		some(6)
		same(fmt.Sprint("round ", round))
		if round == 10 {
			run(`BACKUP TO "/earlier"`, true)
		}
	}
	if worked < 80 {
		t.Errorf("only %d changes worked", worked)
	}
	cut()
	some(20)
	until, cut = connect(t, db, c) // it reads on while not connected, and catches up
	same("after an interruption")
	cut()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// A restored backup goes another way from there, with numbers used before.
	db, i = open("/earlier"), 10_000
	some(60)
	until, cut = connect(t, db, c)
	same("after a backup was restored")
	some(10)
	same("and changed")

	// What an agent may do changes for sessions that are already open.
	bot, err := c.DB().Session("bot", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bot.Exec(`FIND RECORDS IN t`); err != nil {
		t.Fatal(err)
	}
	run(`REVOKE ALL FROM bot; GRANT READ ON KNOWLEDGE TO bot`, true)
	until()
	if _, err := bot.Exec(`FIND RECORDS IN t`); err == nil || !strings.Contains(err.Error(), "no permission") {
		t.Error("a permission that was taken away still works on the copy:", err)
	}
	bot.Close()

	s, err := c.DB().Session("user", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`REMEMBER a.b = 1`, `BEGIN`, `BEGIN CONCURRENT`, `CREATE TENANT x`, `CREATE TOKEN FOR bot`, `INSERT INTO t {id: 1}`} {
		if _, err := s.Exec(q); !errors.Is(err, engine.ErrFollows) {
			t.Errorf("%s: %v", q, err)
		}
	}
	if rs, err := s.Exec(`INSPECT COPIES`); err != nil || !strings.Contains(fmt.Sprint(rs[0].Rows), "following") {
		t.Error(rs, err)
	}
	s.Close()
	cut()
	if err := errors.Join(c.Close(), db.Close()); err != nil {
		t.Fatal(err)
	}
}

// Each query sees one state of the original, while changes and interruptions go on.
func TestReadingWhileFollowing(t *testing.T) {
	db, err := Open("/db", Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := db.Session("user", false)
	if err != nil {
		t.Fatal(err)
	}
	// The sum over the accounts is always 0.
	if _, err := s.Exec(`CREATE COLLECTION t WITH SCHEMA {id: INT PRIMARY KEY, n: INT}; CREATE INDEX t_n ON t (n)`); err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		if _, err := s.Exec(`INSERT INTO t {id: $1, n: 0}`, i); err != nil {
			t.Fatal(err)
		}
	}
	c, err := OpenCopy("/copy", Options{Engine: engine.Options{FS: vfs.NewMem(), CachePages: 40, CheckpointBytes: 200 << 10}})
	if err != nil {
		t.Fatal(err)
	}
	until, cut := connect(t, db, c)
	until()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		rng := rand.New(rand.NewSource(1))
		for {
			select {
			case <-stop:
				return
			default:
				a, b, n := rng.Intn(60), rng.Intn(60), rng.Intn(100)
				if _, err := s.Exec(`BEGIN; UPDATE t SET n = n + $1 WHERE id = $2; UPDATE t SET n = n - $1 WHERE id = $3; COMMIT`, n, a, b); err != nil {
					t.Error(err)
					return
				}
			}
		}
	})
	var reads [3]int
	for r := range reads {
		wg.Go(func() {
			s, err := c.DB().Session("user", false)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			for {
				select {
				case <-stop:
					return
				default:
				}
				rs, err := s.Exec(`SELECT SUM(n), COUNT(*) FROM t`)
				if err != nil || fmt.Sprint(rs[0].Rows) != "[[0 60]]" {
					t.Error("not one state: ", rs[0].Rows, err)
					return
				}
				reads[r]++
			}
		})
	}
	for range 12 {
		time.Sleep(60 * time.Millisecond)
		cut()
		time.Sleep(5 * time.Millisecond)
		until, cut = connect(t, db, c)
	}
	close(stop)
	wg.Wait()
	until()
	cut()
	if reads[0] < 20 {
		t.Error("few reads:", reads)
	}
	s.Close()
	if err := errors.Join(c.Close(), db.Close()); err != nil {
		t.Fatal(err)
	}
}
