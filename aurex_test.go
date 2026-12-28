package aurex

import (
	"fmt"
	"maps"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

type env struct {
	t   testing.TB
	db  *DB
	s   *Session
	mu  sync.Mutex // embeddings are saved in the background
	now time.Time
}

// tick is a clock that moves on by a second each time.
func (e *env) tick() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(time.Second)
	return e.now
}

func setup(t testing.TB) *env {
	e := &env{t: t, now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
	db, err := Open("/db", Options{Engine: engine.Options{FS: vfs.NewMem()}, Now: e.tick})
	if err != nil {
		t.Fatal(err)
	}
	e.db = db
	e.s = e.session("user", false)
	return e
}

func (e *env) session(agent string, locked bool) *Session {
	e.t.Helper()
	s, err := e.db.Session(agent, locked)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func text(rs []*Result) string {
	var b strings.Builder
	for _, r := range rs {
		for _, row := range r.Rows {
			fmt.Fprintln(&b, strings.Trim(fmt.Sprint(row), "[]"))
		}
		fmt.Fprintln(&b, r.Message)
		for _, n := range r.Notices {
			fmt.Fprintln(&b, "note:", n)
		}
	}
	return b.String()
}

func do(t testing.TB, s *Session, q string) string {
	t.Helper()
	rs, err := s.Exec(q)
	if err != nil {
		t.Fatalf("%s\n%v", q, err)
	}
	return text(rs)
}

// has runs AQL and requires the output to contain every string, or not to
// contain those starting with "!".
func (e *env) has(q string, want ...string) {
	e.t.Helper()
	contains(e.t, q, do(e.t, e.s, q), want)
}

func contains(t testing.TB, q, out string, want []string) {
	t.Helper()
	for _, w := range want {
		if no, neg := strings.CutPrefix(w, "!"); neg == strings.Contains(out, map[bool]string{true: no, false: w}[neg]) {
			t.Fatalf("%s\noutput should satisfy %q:\n%s", q, w, out)
		}
	}
}

func fails(t testing.TB, s *Session, q string, want ...string) {
	t.Helper()
	_, err := s.Exec(q)
	if err == nil {
		t.Fatalf("%s\nsucceeded, want error %q", q, want)
	}
	contains(t, q, err.Error(), want)
}

func (e *env) fails(q string, want ...string) { e.t.Helper(); fails(e.t, e.s, q, want...) }

func TestStalenessSpreads(t *testing.T) {
	e := setup(t)
	e.has(`REMEMBER a.x = 1; REMEMBER a.y = 2 DERIVED FROM k1; REMEMBER a.z = 3 DERIVED FROM k2; DECIDE "go" BECAUSE k3`, "k4")
	e.has(`IMPACT k1`, "3 claims rest on k1, including 1 decision")
	e.has(`REVISE k1 TO 5`, "now stale: k2, k3, k4")
	e.has(`RECALL a`, "k1", "!k2", "!k3 ", "2 claims hidden as stale")
	e.has(`RECALL a INCLUDE STALE`, "k2", "k1 was revised", "k2 is stale")
	e.has(`INSPECT DECISIONS`, "stale: k3 is stale")
	e.fails(`VALIDATE k3`, "cannot rely on k2") // must be repaired from the root up
	e.fails(`REMEMBER a.w = 1 DERIVED FROM k3`, "cannot rely on k3")
	e.has(`VALIDATE k2; VALIDATE k3; VALIDATE k4; RECALL *`, "k2", "k3", "k4", "!hidden")
	e.has(`CONFIRM k1; RECALL *`, "!hidden") // confirming does not change content
	e.has(`INVALIDATE k1 BECAUSE "retracted"; RECALL * INCLUDE ALL`, "invalidated: retracted", "k1 is invalidated")
	e.has(`HISTORY k1`, "remember", "revise", "confirm", "invalidate")
	e.fails(`REVISE k1 TO 1`, "is invalidated")
}

func TestKindsAreKeptApart(t *testing.T) {
	e := setup(t)
	e.fails(`REMEMBER a.x = 1 AS FACT`, "needs EVIDENCE")
	e.fails(`REMEMBER a.x = 1 AS INFERENCE`, "DERIVED FROM")
	e.has(`REMEMBER a.x = 1 AS HYPOTHESIS`, "confidence 0.30") // failed attempts use no ids
	e.has(`REMEMBER a.y = 1 DERIVED FROM k1`, "inference", "confidence 0.18")
	for _, k := range []string{"k1", "k2"} {
		e.fails(`REMEMBER a.z = 1 AS FACT EVIDENCE "e" DERIVED FROM `+k, "a fact cannot rest on "+k)
	}
	e.fails(`REVISE k2 AS FACT EVIDENCE "e"`, "a fact cannot rest on k1")
	e.fails(`REVISE k1 DERIVED FROM k2`, "circular")
	e.fails(`REVISE k1 DERIVED FROM k1`, "circular")
	// Weakening a premise later cannot leave a fact standing on it.
	e.has(`REMEMBER b.x = 1; REMEMBER b.y = 1 AS FACT EVIDENCE "e" DERIVED FROM k3; REVISE k3 AS HYPOTHESIS`, "now stale: k4")
	e.fails(`VALIDATE k4`, "a fact cannot rest on k3")
	e.fails(`REVISE k99 TO 1`, "does not exist")
}

func TestValidityAndTimeTravel(t *testing.T) {
	e := setup(t)
	e.has(`REMEMBER a.price = 1 VALID UNTIL "2026-07-01"; REMEMBER a.price = 2 VALID FROM "2026-07-01"; REMEMBER a.view = "cheap" DERIVED FROM k1; DECIDE "buy" BECAUSE k3`)
	e.has(`RECALL a.price`, "k1", "!disputed", "1 claim hidden as pending")
	e.has(`RECALL a.price VALID AT "2026-07-01"`, "k2", "hidden as expired")
	e.now = time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	e.has(`INSPECT DECISIONS`, "stale")
	e.has(`INVALIDATE k1 AS WRONG; REMEMBER a.later = 1`)
	e.has(`RECALL a AS OF k4`, "k1", "k3", "!later", "!stale") // as the decision saw it
	e.has(`WHY k4 AS OF k4`, "active", "!stale")
	e.has(`RECALL a AS OF "2026-06-15"`, "k1", "!later")
	e.has(`RECALL a AS OF "2020-01-01"`, "0 claims")
	e.fails(`REMEMBER a.b = 1 VALID FROM "2026-02-01" VALID UNTIL "2026-01-01"`, "must be before")
}

func TestDisputesAndReconcile(t *testing.T) {
	e := setup(t)
	e.has(`REMEMBER a.x = 1 CONFIDENCE 0.9; REMEMBER a.x = 2 CONFIDENCE 0.5`, "contradicted by k1")
	e.has(`REMEMBER a.x = 1.0; REMEMBER a.x = 7 AS HYPOTHESIS; REMEMBER a.t HAS 1; REMEMBER a.t HAS 2`, "k3 is disputed: contradicted by k2", "!k4 is", "!k6 is")
	e.has(`INSPECT CONFLICTS`, "3 claims")
	e.has(`RECONCILE a.x`, "PREFER k1", "nothing was changed")
	e.has(`INSPECT CONFLICTS`, "3 claims")
	e.fails(`RECONCILE a.x PREFER k4`, "not one of the disputed")
	e.has(`RECONCILE a.x PREFER k1 BECAUSE "audited"; INSPECT CONFLICTS`, "invalidated k2", "0 claims")
	e.has(`HISTORY k2`, "in favour of k1: audited")
	e.fails(`RECONCILE a.x`, "disputed")
}

func TestTrustIsLearned(t *testing.T) {
	e := setup(t)
	for i := range 4 {
		e.has(fmt.Sprintf(`REMEMBER s%d.x = 1 SOURCE "blog" CONFIDENCE 1`, i), "confidence 1.00")
	}
	e.has(`INVALIDATE k1 AS WRONG; INVALIDATE k2 AS WRONG; INVALIDATE k3`)
	e.has(`RECALL s3`, "0.667") // 4 / (4 + 2)
	e.has(`REMEMBER s3.y = 1 DERIVED FROM k4 CONFIDENCE 0.9`, "confidence 0.60")
	e.has(`CONFIRM k4; INSPECT SOURCES`, "blog 4 1 2 0.714")
	e.has(`RECALL * AS OF k8 WHERE id = "k4"`, "0.667")
}

func TestRecallSelection(t *testing.T) {
	e := setup(t)
	e.has(`REMEMBER a.x = "solar power demand" EVIDENCE "e"; REMEMBER b.x = "wind power"; REMEMBER c.x = "coal"`)
	e.has(`RECALL * MATCHING "Solar POWER"`, "k1", "k2", "!k3")
	if out := do(t, e.s, `RECALL * MATCHING "solar power"`); strings.Index(out, "k1") > strings.Index(out, "k2") {
		t.Fatal("the better match should come first:\n" + out)
	}
	e.has(`RECALL * REQUIRE EVIDENCE`, "k1", "!k2")
	e.has(`RECALL * WHERE value CONTAINS "power" AND confidence >= 0.5 LIMIT 1`, "1 claim")
	e.has(`RECALL * BUDGET 30 TOKENS`, "1 claim, about", "2 claims left out")
	e.fails(`RECALL * WHERE colour = 1`, "no field")
}

const forked = `REMEMBER a.x = 1; REMEMBER a.y = 1; BRANCH r;`

// Every part of a claim that people write in is searchable.
func TestMatchingLooksEverywhere(t *testing.T) {
	e := setup(t)
	e.has(`REMEMBER alpha.beta = "gamma" EVIDENCE "page delta", "epsilon.pdf" NOTE "zeta"; REMEMBER other.thing = 1`)
	for _, w := range []string{"ALPHA", "beta", "gamma", "delta", "epsilon", "zeta", "nothing zeta"} {
		e.has(`RECALL * MATCHING "`+w+`"`, "alpha.beta", "!other.thing")
		e.has(`RECALL alpha MATCHING "`+w+`"`, "alpha.beta")
	}
	for _, w := range []string{"nothing", "alph", "!?"} {
		e.has(`RECALL * MATCHING "`+w+`"`, "!alpha.beta", "!other.thing")
	}
}

func TestMerge(t *testing.T) {
	for _, c := range []struct {
		name, branch, main string
		conflict           string // expected when no preference is given
		preferBranch       []string
		preferTarget       []string
	}{
		{"clean", `REVISE k1 TO 2; REMEMBER a.z = 3 DERIVED FROM k1`, `REMEMBER b.x = 1`, "",
			[]string{"a.x = 2", "a.z = 3", "b.x = 1", "!stale"}, []string{"a.x = 2", "a.z = 3"}},
		{"both edited", `REVISE k1 TO 2; REMEMBER a.z = 3 DERIVED FROM k1`, `REVISE k1 TO 9`, "changed on both sides",
			[]string{"a.x = 2", "a.z = 3", "!stale"}, []string{"a.x = 9", "!a.z = 3"}},
		{"contradiction", `REMEMBER c.p = 1`, `REMEMBER c.p = 2`, "contradicts",
			[]string{"c.p = 1 observation 0.8 active", "c.p = 2 observation 0.8 invalidated: superseded"}, []string{"c.p = 2 observation 0.8 active", "!c.p = 1"}},
		{"premise changed", `DECIDE "go" BECAUSE k1`, `REVISE k1 TO 9`, "rests on k1, which has changed on main: now a.x = 9",
			[]string{"go", "stale: k1 was revised"}, []string{"a.x = 9", "!go"}},
		// Dropping the invalidation of k1 brings k1 back, which contradicts the new claim.
		{"cascade", `INVALIDATE k1; REMEMBER a.x = 5`, `REVISE k1 TO 9`, "changed on both sides",
			[]string{"a.x = 5 observation 0.8 active"}, []string{"a.x = 9", "!a.x = 5", "!disputed"}},
		{"moot confirmation", `CONFIRM k1`, `REVISE k1 TO 9`, "",
			[]string{"a.x = 9"}, []string{"a.x = 9"}},
	} {
		for _, prefer := range []string{"", "BRANCH", "TARGET"} {
			t.Run(c.name+" "+prefer, func(t *testing.T) {
				e := setup(t)
				e.has(forked + c.branch + `; USE BRANCH main; ` + c.main)
				if prefer == "" && c.conflict != "" {
					before := do(t, e.s, `RECALL * INCLUDE ALL`)
					e.fails(`MERGE r`, c.conflict, "nothing was changed")
					e.has(`INSPECT MERGE r`, "conflict", c.conflict)
					if after := do(t, e.s, `RECALL * INCLUDE ALL`); before != after {
						t.Fatal("a refused merge changed something")
					}
					return
				}
				q, want := `MERGE r`, c.preferBranch
				if prefer != "" {
					q += " PREFER " + prefer
				}
				if prefer == "TARGET" {
					want = c.preferTarget
				}
				e.has(q)
				e.has(`RECALL * INCLUDE ALL`, want...)
				e.fails(`USE BRANCH r; REMEMBER q.q = 1`, "is merged")
			})
		}
	}
}

func TestBranchIsolation(t *testing.T) {
	e := setup(t)
	e.has(forked+`REVISE k1 TO 2; USE BRANCH main; RECALL a.x`, "a.x = 1")
	e.has(`REVISE k2 TO 7`)
	e.has(`USE BRANCH r; RECALL a`, "a.x = 2", "a.y = 1", "!a.y = 7")
	e.has(`BRANCH child; REMEMBER n.n = 1; REVISE k1 TO 3; USE BRANCH main`)
	e.fails(`MERGE r`, "open branch")
	e.has(`MERGE child; USE BRANCH r; RECALL *`, "into r", "a.x = 3", "n.n = 1")
	e.has(`MERGE r; RECALL *`, "a.x = 3", "a.y = 7", "n.n = 1")
	e.fails(`BRANCH r`, "already exists")
	e.fails(`DISCARD BRANCH main`, "cannot be discarded")
	e.has(`BRANCH d; REVISE k1 TO 8; DISCARD BRANCH d; RECALL a.x`, "now on main", "a.x = 3")
}

// Merges of random edits match a map-based model. Each claim has its own subject,
// so only edit conflicts are possible.
func TestMergeAgainstModel(t *testing.T) {
	const gone = -1
	for seed := range int64(60) {
		e, rng := setup(t), rand.New(rand.NewSource(seed))
		edit := func(m map[string]int) map[string]bool {
			touched := map[string]bool{}
			for range rng.Intn(8) {
				var live []string
				for k, v := range m {
					if v != gone {
						live = append(live, k)
					}
				}
				sort.Strings(live)
				if len(live) == 0 || rng.Intn(3) == 0 {
					n := rng.Intn(1000)
					out := do(t, e.s, fmt.Sprintf(`REMEMBER s%d.v HAS %d`, rng.Intn(1e9), n))
					id := strings.TrimSuffix(strings.Fields(out)[1], ":")
					m[id], touched[id] = n, true
					continue
				}
				id, n := live[rng.Intn(len(live))], rng.Intn(1000)
				if rng.Intn(4) == 0 {
					e.has("INVALIDATE " + id)
					n = gone
				} else {
					e.has(fmt.Sprintf("REVISE %s TO %d", id, n))
				}
				m[id], touched[id] = n, true
			}
			return touched
		}
		main := map[string]int{}
		edit(main)
		for round := range 4 {
			branch := maps.Clone(main)
			name := fmt.Sprintf("b%d", round)
			e.has("BRANCH " + name)
			ours := edit(branch)
			e.has("USE BRANCH main")
			theirs := edit(main)
			clash := false
			for id := range ours {
				clash = clash || theirs[id]
			}
			prefer := []string{"BRANCH", "TARGET"}[rng.Intn(2)]
			if clash {
				e.fails("MERGE "+name, "both sides")
			}
			e.has("MERGE " + name + " PREFER " + prefer)
			for id := range ours {
				if !theirs[id] || prefer == "BRANCH" {
					main[id] = branch[id]
				}
			}
			got := map[string]string{}
			rs, err := e.s.Exec("RECALL * INCLUDE ALL")
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rs[0].Rows {
				got[r[0].(string)] = r[1].(string) + "|" + r[4].(string)
			}
			if len(got) != len(main) {
				t.Fatalf("seed %d: %d claims, want %d", seed, len(got), len(main))
			}
			for id, v := range main {
				if ok := v == gone && strings.Contains(got[id], "|invalidated") ||
					strings.HasSuffix(got[id], fmt.Sprintf(" HAS %d|active", v)); !ok {
					t.Fatalf("seed %d: %s is %q, want %d", seed, id, got[id], v)
				}
			}
		}
	}
}

func TestSandbox(t *testing.T) {
	e := setup(t)
	e.has(`REGISTER AGENT bot SANDBOXED; REMEMBER a.x = 1; BRANCH other; USE BRANCH main;
		CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY}`)
	b := e.session("bot", true)
	for _, q := range []string{
		`REMEMBER a.y = 1`, `REVISE k1 TO 2`, `INVALIDATE k1`, `CONFIRM k1`, `DECIDE "d" BECAUSE k1`,
		`REGISTER AGENT x`, `ASSIGN TASK "t" TO bot`, `INSERT INTO c {id: 1}`, `UPDATE c SET id = 1 ALL`,
		`REMOVE FROM c ALL`, `DROP COLLECTION c`, `CREATE COLLECTION d WITH SCHEMA {id: INT PRIMARY KEY}`,
		`DISCARD BRANCH other`, `MERGE other`,
	} {
		fails(t, b, q, "sandboxed")
	}
	fails(t, b, `USE AGENT user`, "locked")
	fails(t, b, `USE BRANCH other; REMEMBER a.y = 1`, "sandboxed")
	do(t, b, `USE BRANCH main; BRANCH mine; REVISE k1 TO 2; BRANCH sub; REMEMBER a.z = 1; MERGE sub; FIND RECORDS IN c`)
	fails(t, b, `MERGE mine`, "sandboxed")
	e.has(`RECALL a.x`, "a.x = 1")
	e.has(`MERGE mine; RECALL a`, "a.x = 2", "a.z = 1") // a trusted agent reviews and merges
}

func TestTasks(t *testing.T) {
	e := setup(t)
	e.has(`REGISTER AGENT bot; ASSIGN TASK "crawl" TO bot`, "assigned t1")
	e.fails(`RESUME t1`, "assigned to bot")
	old, fresh := e.session("bot", true), e.session("bot", true)
	fails(t, old, `CHECKPOINT t1 STATE "x"`, "RESUME t1")
	contains(t, "", do(t, old, `RESUME t1; CHECKPOINT t1 STATE "page 3"`), []string{"no checkpoint yet"})
	contains(t, "", do(t, fresh, `RESUME t1`), []string{"attempt 2", "page 3"})
	fails(t, old, `CHECKPOINT t1 STATE "page 4"`, "resumed by another session")
	fails(t, old, `COMPLETE t1`, "resumed by another session")
	do(t, fresh, `CHECKPOINT t1 STATE "page 9"; COMPLETE t1 RESULT "ok"`)
	fails(t, fresh, `RESUME t1`, "already done")
	fails(t, fresh, `CHECKPOINT t1 STATE "z"`, "already done")
	e.has(`INSPECT TASKS`, "done", "page 9", "ok")
}

func TestTransactions(t *testing.T) {
	e := setup(t)
	e.has(`REGISTER AGENT bot; ASSIGN TASK "t" TO user`)
	e.fails(`BEGIN; REMEMBER a.x = 1; RESUME t1; USE AGENT bot; BRANCH r; REVISE k99 TO 1`, "k99", "rolled back")
	if e.s.InTransaction() || e.s.Agent() != "user" || e.s.Branch() != "main" {
		t.Fatal("session state was not restored")
	}
	e.has(`RECALL *; INSPECT BRANCHES`, "0 claims", "!r main")
	e.fails(`CHECKPOINT t1 STATE "x"`, "RESUME t1")
	e.has(`BEGIN; REMEMBER a.x = 1; RECALL *; ROLLBACK; RECALL *`, "1 claim", "0 claims")
	e.has(`BEGIN; REMEMBER a.x = 1; BRANCH r; COMMIT; RECALL *`, "committed", "1 claim")
	if e.s.Branch() != "r" {
		t.Fatal("branch switch lost at commit")
	}
	e.fails(`COMMIT`, "not in a transaction")
	e.fails(`BEGIN; BEGIN`, "already in")
	e.fails(`REMEMBER z.z = 1; oops`, "expected a statement")
	e.has(`RECALL z`, "0 claims") // nothing runs if anything fails to parse
	e.has(`BEGIN; REMEMBER z.z = 1`)
	e.s.Close()
	e.s = e.session("user", false)
	e.has(`RECALL z`, "0 claims")
}

func TestRecords(t *testing.T) {
	e := setup(t)
	e.has(`CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, name: TEXT NOT NULL, score: FLOAT, at: TIMESTAMP, ok: BOOL};
		INSERT INTO c {id: 10, name: "ann", score: 2}, {id: -5, name: "bob", at: "2026-01-02"}, {id: 9, name: "cy", score: 1.5, ok: TRUE}`, "3 records")
	e.has(`FIND id IN c`, "-5\n9\n10\n") // numeric, not textual, order
	e.has(`FIND name IN c WHERE score > 1 ORDER BY score DESC LIMIT 1`, "ann", "!cy")
	e.has(`FIND name IN c ORDER BY score`, "bob\ncy\nann")
	e.has(`FIND name IN c WHERE at < "2026-01-02T01:00:00+00:30"`, "bob")
	e.has(`FIND name IN c WHERE id = 9 AND name = "cy"; FIND name IN c WHERE id = 9 AND name = "x"`, "cy\n1 record", "0 records")
	e.has(`UPDATE c SET score = NULL, ok = FALSE WHERE id = 10; FIND RECORDS IN c WHERE score IS NULL AND ok = FALSE`, "updated 1 record", "ann")
	e.fails(`INSERT INTO c {id: 11, name: "new"}, {id: 9, name: "dup"}`, "id = 9 already exists")
	e.has(`FIND id IN c WHERE id = 11`, "0 records") // the statement is atomic
	for q, want := range map[string]string{
		`INSERT INTO c {id: 1}`:                    "name needs a value",
		`INSERT INTO c {name: "x"}`:                "id needs a value",
		`INSERT INTO c {id: "1", name: "x"}`:       "cannot hold",
		`INSERT INTO c {id: 1, nam: "x"}`:          "no field nam",
		`UPDATE c SET name = NULL ALL`:             "name needs a value",
		`UPDATE c SET id = 1 ALL`:                  "primary key",
		`FIND RECORDS IN c WHERE nme = "x"`:        "no field nme",
		`FIND RECORDS IN c WHERE id = "x"`:         "cannot hold",
		`FIND nme IN c`:                            "no field nme",
		`FIND RECORDS IN nope`:                     "does not exist",
		`CREATE COLLECTION d WITH SCHEMA {a: INT}`: "needs one primary key",
	} {
		e.fails(q, want)
	}
	e.fails(`BRANCH r; DROP COLLECTION c`, "only from main")
	e.has(`USE BRANCH main; REMOVE FROM c WHERE id < 9; REMOVE FROM c ALL; DROP COLLECTION c; INSPECT COLLECTIONS; INSPECT DATABASE`, "removed 1 record", "removed 2 records", "intact")
	e.fails(`FIND RECORDS IN c`, "does not exist")
}

// Knowledge and task progress saved in one transaction survive a power cut
// together or not at all, wherever it falls.
func TestCrashKeepsKnowledgeAndProgressTogether(t *testing.T) {
	const steps = 12
	opts := func(fs vfs.FS) Options {
		return Options{Engine: engine.Options{FS: fs, PageSize: 4096, CachePages: 16, CheckpointBytes: 60 << 10}}
	}
	work := func(fs vfs.FS) (acked int) {
		db, err := Open("/db", opts(fs))
		if err != nil {
			return 0
		}
		defer db.Close()
		s, err := db.Session("user", false)
		if err != nil {
			return 0
		}
		if _, err := s.Exec(`ASSIGN TASK "t" TO user; RESUME t1`); err != nil {
			return 0
		}
		for i := 1; i <= steps; i++ {
			if _, err := s.Exec(fmt.Sprintf(`BEGIN; REMEMBER step.done HAS %d; CHECKPOINT t1 STATE "%d"; COMMIT`, i, i)); err != nil {
				return acked
			}
			acked = i
		}
		return acked
	}
	probe := vfs.NewMem()
	if work(probe) != steps {
		t.Fatal("workload failed without a crash")
	}
	partial := 0
	for at := 1; at <= probe.Ops(); at++ {
		for v := range int64(4) {
			fs := vfs.NewMem()
			fs.CrashAt(at)
			acked := work(fs)
			db, err := Open("/db", opts(fs.AfterCrash(rand.New(rand.NewSource(int64(at)<<8|v)))))
			if err != nil {
				t.Fatalf("crash at %d: %v", at, err)
			}
			s, err := db.Session("user", false)
			if err != nil {
				t.Fatal(err)
			}
			rs, err := s.Exec(`INSPECT DATABASE; RECALL step; INSPECT TASKS`)
			if err != nil {
				t.Fatalf("crash at %d: %v", at, err)
			}
			claims, saved := len(rs[1].Rows), 0
			if len(rs[2].Rows) > 0 {
				fmt.Sscan(rs[2].Rows[0][5].(string), &saved)
			}
			if claims != saved || saved < acked || saved > acked+1 {
				t.Fatalf("crash at %d: %d claims, checkpoint %d, acknowledged %d", at, claims, saved, acked)
			}
			if saved > 0 && saved < steps {
				partial++
			}
			db.Close()
		}
	}
	if partial == 0 {
		t.Fatal("no crash landed in the middle of the work")
	}
	t.Logf("%d disk operations, 4 outcomes each", probe.Ops())
}

func TestConcurrentSessions(t *testing.T) {
	e := setup(t)
	e.db.now = time.Now
	done := make(chan error)
	for g := range 4 {
		s := e.session("user", false)
		go func() {
			var err error
			for i := 0; i < 25 && err == nil; i++ {
				_, err = s.Exec(fmt.Sprintf(`BEGIN; REMEMBER g%d.n HAS %d; RECALL g%d; COMMIT; RECALL *`, g, i, g))
			}
			done <- err
		}()
	}
	for range 4 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	e.has(`RECALL *; INSPECT DATABASE`, "100 claims", "intact")
}

func BenchmarkKnowledge(b *testing.B) {
	db, err := Open(b.TempDir(), Options{})
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	s, _ := db.Session("user", false)
	const n = 10_000
	start := time.Now()
	for i := 0; i < n; i += 500 {
		var q strings.Builder
		q.WriteString("BEGIN;")
		for j := i; j < i+500; j++ {
			fmt.Fprintf(&q, `REMEMBER subject%d.attribute%d = "some value %d" SOURCE "source %d" EVIDENCE "page %d";`, j/10, j%10, j, j%50, j)
		}
		do(b, s, q.String()+"COMMIT")
	}
	b.Logf("loaded %d claims at %.0f per second", n, n/time.Since(start).Seconds())
	b.Run("RememberDurable", func(b *testing.B) {
		for i := 0; b.Loop(); i++ {
			do(b, s, fmt.Sprintf(`REMEMBER bench%d.x = %d`, i, i))
		}
	})
	b.Run("RecallSubject", func(b *testing.B) {
		for i := 0; b.Loop(); i++ {
			do(b, s, fmt.Sprintf(`RECALL subject%d`, i%1000))
		}
	})
	b.Run("RecallEverything", func(b *testing.B) {
		for b.Loop() {
			do(b, s, `RECALL * MATCHING "value 77" LIMIT 10`)
		}
	})
	b.Run("RecallRareWord", func(b *testing.B) {
		for b.Loop() {
			do(b, s, `RECALL * MATCHING "77" LIMIT 10`)
		}
	})
}
