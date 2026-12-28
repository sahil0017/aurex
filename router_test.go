package aurex

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

func refuse(t *testing.T, s *Session, q, want string) {
	t.Helper()
	if _, err := s.Exec(q); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s\ngave %v, not %q", q, err, want)
	}
}

func TestSearchByMeaning(t *testing.T) {
	e := setup(t)
	e.has(`REMEMBER cat.is = "a small pet" EMBEDDING [1, 0.1, 0] CONFIDENCE 0.8;
		REMEMBER dog.is = "a loyal animal" EMBEDDING [0.9, 0.3, 0] CONFIDENCE 0.8;
		REMEMBER tax.due = "in April" EMBEDDING [0, 0, 1] CONFIDENCE 0.8;
		REMEMBER plain.x = "pet food" CONFIDENCE 0.8`)
	e.has(`RECALL * NEAR [1, 0, 0]`, "k1", "k2", "!k3", "!k4", "1 claim could not be compared")
	e.has(`RECALL * NEAR k1`, "k2", "!k1 ", "!k3")
	e.has(`RECALL * NEAR [1, 0, 0] LIMIT 1`, "k1", "!k2")
	e.has(`RECALL dog NEAR [1, 0, 0]`, "k2", "!k1 ")
	e.has(`RECALL * MATCHING "pet" NEAR [1, 0, 0]`, "k1", "k2", "k4") // words or meaning
	refuse(t, e.s, `RECALL * NEAR [1, 0]`, "has 2 numbers, but those in this database have 3")
	refuse(t, e.s, `RECALL * NEAR k4`, "k4 has no embedding")
	refuse(t, e.s, `REMEMBER a.b = 1 EMBEDDING [0, 0, 0]`, "not all zero")
	refuse(t, e.s, `REMEMBER a.b = 1 EMBEDDING []`, "expected a quoted string, number")
	e.has(`RECALL a`, "!a.b")

	// Embeddings belong to text: new text loses it, the same text keeps it.
	e.has(`EMBED k4 AS [0.8, 0, 0]; RECALL * NEAR [1, 0, 0]`, "k4")
	e.has(`REVISE k1 CONFIDENCE 0.7`, "!NEAR")
	e.has(`RECALL * NEAR [1, 0, 0]`, "k1")
	e.has(`REVISE k1 TO "a big pet"`, "NEAR cannot find k1")
	e.has(`RECALL * NEAR [1, 0, 0]`, "!k1 ")
	e.has(`REVISE k1 TO "tax adviser" EMBEDDING [0, 0, 1]; RECALL * NEAR [0, 0, 1]`, "k1", "k3", "!k2")

	// A revised embedding on a branch leaves the original alone, even for the same text.
	e.has(`BRANCH b; REVISE k2 EMBEDDING [0, 0, 1]; RECALL * NEAR [0, 0, 1]`, "k2")
	e.has(`USE BRANCH main; RECALL * NEAR [0, 0, 1]`, "!k2")
	e.has(`MERGE b; RECALL * NEAR [0, 0, 1]`, "k2")

	e.has(`CONNECT p TO q AS r; CONNECT q TO s AS r; TRACE FROM p`, "2 entities")
	e.has(`BEGIN; REMEMBER z.z = "z" EMBEDDING [0, 1, 0]; RECALL z NEAR [0, 1, 0]`, "z.z")
	e.has(`ROLLBACK; RECALL * NEAR [0, 1, 0]`, "!z.z")
	e.has(`EXPLAIN ANALYZE RECALL * NEAR [1, 0, 0]`, "compare embeddings in memory", "until 10 are certain")
	e.has(`INSPECT ROUTER`, "claims: every header, then embeddings", "claims: subject index, then embeddings", "embeddings (")
}

func TestApproximateSearch(t *testing.T) {
	e := setup(t)
	few := do(t, e.s, `REMEMBER a.b = "x" EMBEDDING [1, 0, 0]; RECALL * NEAR [1, 0, 0] APPROXIMATE`)
	contains(t, "few", few, []string{"a.b", "!approximate"}) // too few to group, so exact

	e.db.router.GroupFrom = 1000
	r := rand.New(rand.NewSource(1))
	add := func(s *Session, topic string, at, n int) {
		var q strings.Builder
		q.WriteString("BEGIN;")
		for i := range n {
			x := []float64{r.Float64() / 5, r.Float64() / 5, r.Float64() / 5}
			x[at]++
			fmt.Fprintf(&q, "REMEMBER %s.n%d = \"%s %d\" EMBEDDING [%.4f, %.4f, %.4f];", topic, i, topic, i, x[0], x[1], x[2])
		}
		do(t, s, q.String()+"COMMIT")
	}
	for i, topic := range []string{"cats", "tax", "rain"} {
		add(e.s, topic, i, 4000)
	}
	e.has(`RECALL * NEAR [0, 1, 0]`, "tax 1", "!cats", "!approximate")
	// The first does not wait for groups to be made.
	e.has(`RECALL * NEAR [0, 1, 0] APPROXIMATE`, "tax", "!cats", "!approximate")
	e.db.router.WaitForGroups()
	e.has(`RECALL * NEAR [0, 1, 0] APPROXIMATE`, "tax", "!cats", "of 12001 embeddings were compared")
	e.has(`RECALL * NEAR [0, 1, 0] APPROXIMATE WHERE subject = "rain" LIMIT 3`, "3 claims", "rain", "!tax") // looks further until it has 3
	e.has(`RECALL rain NEAR [0, 1, 0] APPROXIMATE`, "rain", "!approximate")
	e.has(`EXPLAIN RECALL * NEAR [0, 1, 0] APPROXIMATE`, "or with 1000 embeddings or more")
	e.has(`EXPLAIN ANALYZE RECALL * NEAR [0, 1, 0] APPROXIMATE`, "groups of embeddings most like it", "!every claim")
	e.has(`INSPECT ROUTER`, "claims: nearest groups of embeddings")
	e.has(`BEGIN; REMEMBER new.one = "just now" EMBEDDING [0, 1, 0] CONFIDENCE 1; RECALL * NEAR [0, 1, 0] APPROXIMATE LIMIT 1`, "just now", "approximate")
	e.has(`ROLLBACK; RECALL * NEAR [0, 1, 0] APPROXIMATE`, "!just now", "approximate")
	refuse(t, e.s, `RECALL * APPROXIMATE`, "APPROXIMATE")

	// Each search finds what was just written, while others write and groups are remade.
	var wg sync.WaitGroup
	for g := range 4 {
		s := e.session("user", false)
		wg.Go(func() {
			for i := range 40 {
				at := fmt.Sprintf("[%d, %d, -1]", g+1, i+1)
				rs, err := s.Exec(fmt.Sprintf(`REMEMBER g%d.n%d = "mine" EMBEDDING %s CONFIDENCE 1; RECALL * NEAR %s APPROXIMATE LIMIT 1`, g, i, at, at))
				if err != nil {
					t.Error(err)
					return
				}
				if got := text(rs[1:]); !strings.Contains(got, "mine") || !strings.Contains(got, "approximate") {
					t.Errorf("search %d.%d gave %s", g, i, got)
				}
			}
		})
	}
	for i, topic := range []string{"dogs", "law", "snow"} {
		add(e.s, topic, i, 2500)
	}
	wg.Wait()
	do(t, e.s, `INSPECT DATABASE`)
}

func TestWarm(t *testing.T) {
	fs := vfs.NewMem()
	open := func(memory int) (*DB, *Session) {
		db, err := Open("/db", Options{Engine: engine.Options{FS: fs}, EmbeddingMemory: memory})
		if err != nil {
			t.Fatal(err)
		}
		s, err := db.Session("user", false)
		if err != nil {
			t.Fatal(err)
		}
		return db, s
	}
	db, s := open(0)
	const n = 8000 // more than an approximate search looks at
	var q strings.Builder
	for i := range n {
		at := math.Pi * float64(i) / n // in all directions, so that no group has most of them
		fmt.Fprintf(&q, "REMEMBER a%d.b = %d EMBEDDING [%.6f, %.6f];", i, i, math.Sin(at), math.Cos(at))
	}
	do(t, s, "BEGIN;"+q.String()+"COMMIT")
	db.Close()

	for _, c := range []struct{ memory, held int }{{0, n}, {8 * 100, 100}} { // 8 bytes each
		db, s = open(c.memory)
		db.Warm()
		held := 0
		for range 1000 {
			if _, held, _ = db.router.Memory(); held == c.held {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if held != c.held {
			t.Errorf("%d embeddings in memory, want %d", held, c.held)
		}
		want := "compare embeddings in memory"
		if c.held < n {
			want = fmt.Sprintf("after reading %d from the store", n-c.held)
		}
		contains(t, "search", do(t, s, `EXPLAIN ANALYZE RECALL * NEAR [0, 1] LIMIT 1`), []string{want})
		contains(t, "search", do(t, s, `RECALL * NEAR [0, 1] LIMIT 1`), []string{"a0.b = 0"})
		db.Close()
	}

	// The first approximate search finds groups already made.
	db, s = open(0)
	db.router.GroupFrom = 1000
	db.Warm()
	for i := 0; i < 1000 && db.router.Grouped() == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	contains(t, "search", do(t, s, `RECALL * NEAR [0, 1] APPROXIMATE LIMIT 1`), []string{".b = ", "of 8000 embeddings were compared"})
	db.Close()

	// Closing does not wait for all of them, and leaves nothing running.
	for range 50 {
		db, _ = open(0)
		db.Warm()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSandboxedEmbedding(t *testing.T) {
	e := setup(t)
	e.has(`REMEMBER a.b = "x" EMBEDDING [1, 0]; REGISTER AGENT bot SANDBOXED`)
	bot := e.session("bot", true)
	refuse(t, bot, `EMBED k1 AS [0, 1]`, "sandboxed")
	do(t, bot, `BRANCH mine; CONFIRM k1`) // now has a version on the branch, but not its text
	refuse(t, bot, `EMBED k1 AS [0, 1]`, "affect other branches")
	out := do(t, bot, `REMEMBER c.d = "y"`)
	id := strings.TrimSuffix(strings.Fields(out)[1], ":")
	do(t, bot, `EMBED `+id+` AS [0, 1]; CONFIRM `+id+`; EMBED `+id+` AS [0, 2]`)
	contains(t, "near", do(t, bot, `RECALL * NEAR [0, 1]`), []string{id, "!k1 "})
	e.has(`RECALL * NEAR [1, 0]`, "k1")
}

func TestRouterSurvivesRestart(t *testing.T) {
	fs := vfs.NewMem()
	start := func() (*DB, *Session) {
		db, err := Open("/db", Options{Engine: engine.Options{FS: fs}})
		if err != nil {
			t.Fatal(err)
		}
		s, err := db.Session("user", false)
		if err != nil {
			t.Fatal(err)
		}
		return db, s
	}
	db, s := start()
	do(t, s, `REMEMBER a.b = "old" EMBEDDING [1, 0]; CONNECT a TO b AS r; CONNECT b TO c AS r`)
	before := do(t, s, `REVISE k1 TO "new" EMBEDDING [1, 0.1]; RECALL * NEAR [1, 0]; TRACE FROM a; PATH FROM a TO c`)
	db.Close()
	db, s = start()
	defer db.Close()
	after := do(t, s, `RECALL * NEAR [1, 0]; TRACE FROM a; PATH FROM a TO c`)
	if !strings.Contains(after, "new") || !strings.HasSuffix(before, after) {
		t.Errorf("before:\n%s\nafter:\n%s", before, after)
	}
	contains(t, "explain", do(t, s, `EXPLAIN TRACE FROM a; CONNECT c TO d AS r; EXPLAIN TRACE FROM a; EXPLAIN ANALYZE PATH FROM a TO d`),
		[]string{"graph in memory", "!follow stored relations", "!load the graph"})
	contains(t, "explain in a transaction", do(t, s, `BEGIN; CONNECT d TO e AS r; EXPLAIN TRACE FROM a; EXPLAIN ANALYZE PATH FROM a TO e; COMMIT`),
		[]string{"follow stored relations", "load the graph"})
}

// Sessions that write and search at once each see their own latest work.
func TestRouterConcurrently(t *testing.T) {
	e := setup(t)
	db, err := Open("/db", Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e.db = db
	var wg sync.WaitGroup
	for g := range 6 {
		s := e.session("user", false)
		wg.Go(func() {
			for i := range 25 {
				rs, err := s.Exec(fmt.Sprintf(`REMEMBER g%d.n = %d EMBEDDING [%d, 1]; CONNECT g%d TO g%d-%d AS r; TRACE FROM g%d; RECALL g%d NEAR [1, 0] LIMIT 100; PATH FROM g%d TO g%d-%d; INSPECT ROUTER`,
					g, i, i+1, g, g, i, g, g, g, g, i))
				if err != nil {
					t.Error(err)
					return
				}
				if a, b, c := len(rs[2].Rows), len(rs[3].Rows), len(rs[4].Rows); a != i+1 || b != i+1 || c != 1 {
					t.Errorf("after %d: %d traced, %d recalled, path of %d", i+1, a, b, c)
				}
			}
		})
	}
	wg.Wait()
}

func BenchmarkRouter(b *testing.B) {
	db, err := Open(b.TempDir(), Options{})
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	s, _ := db.Session("user", false)
	r := rand.New(rand.NewSource(1))
	vec := func() string {
		x := make([]string, 384)
		for i := range x {
			x[i] = fmt.Sprintf("%.4f", r.NormFloat64())
		}
		return "[" + strings.Join(x, ",") + "]"
	}
	for i := 0; i < 10_000; i += 500 {
		var q strings.Builder
		q.WriteString("BEGIN;")
		for j := i; j < i+500; j++ {
			fmt.Fprintf(&q, `REMEMBER s%d.a%d = "value %d" EMBEDDING %s; CONNECT n%d TO n%d AS r;`, j/10, j%10, j, vec(), r.Intn(5000), r.Intn(5000))
		}
		do(b, s, q.String()+"COMMIT")
	}
	q := vec()
	start := time.Now()
	do(b, s, `RECALL * NEAR `+q)
	b.Logf("first search, loading embeddings: %v", time.Since(start))
	for _, x := range []struct{ name, q string }{
		{"Near", `RECALL * NEAR ` + q},
		{"NearSubject", `RECALL s7 NEAR ` + q},
		{"NearAndWords", `RECALL * MATCHING "77" NEAR ` + q},
		{"TraceAfterWrite", `CONNECT x TO y AS r; TRACE FROM n1 DEPTH 2`},
		{"TraceInMemory", `TRACE FROM n1 DEPTH 2`},
	} {
		b.Run(x.name, func(b *testing.B) {
			for b.Loop() {
				do(b, s, x.q)
			}
		})
	}
}
