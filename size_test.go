package aurex

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/record"
)

// both runs a statement on two databases, which must answer the same.
func both(t *testing.T, a, b *env, q string) {
	t.Helper()
	b.now = a.now
	x, errA := a.s.Exec(q)
	y, errB := b.s.Exec(q)
	if errA != nil && strings.Contains(errA.Error(), ", column ") {
		t.Fatalf("%s\n%v", q, errA)
	}
	if fmt.Sprint(errA) != fmt.Sprint(errB) || text(x) != text(y) {
		t.Fatalf("%s\n--- one\n%v\n%s--- other\n%v\n%s", q, errA, text(x), errB, text(y))
	}
}

func TestPruneHistory(t *testing.T) {
	e := setup(t)
	e.has(`REMEMBER a.b = "first" CONFIDENCE 0.5`) // k1
	for i := range 5 {
		e.has(fmt.Sprintf(`REVISE k1 TO "value %d"`, i))
	}
	at := e.now.Format(time.RFC3339)
	e.has(`REVISE k1 TO "last"`)
	e.has(`HISTORY k1`, "value 0", "value 3", "!pruned")
	e.fails(`PRUNE HISTORY BEFORE "2999-01-01"`, "up to now")
	e.has(`BEGIN; PRUNE HISTORY BEFORE "`+at+`"; ROLLBACK; HISTORY k1`, "removed 4 replaced versions of 1 claim ", "value 3")
	e.has(`PRUNE HISTORY BEFORE "`+at+`"`, "removed 4 replaced versions of 1 claim ", "compact")
	e.has(`PRUNE HISTORY BEFORE "`+at+`"`, "removed 0")
	e.has(`HISTORY k1`, "first", "value 4", "last", "!value 3", "history was pruned")
	e.has(`RECALL a AS OF "`+at+`"`, "value 4")
	e.has(`RECALL a; INSPECT DATABASE`, "last", "intact")
	e.fails(`RECALL a AS OF "2026-06-01T00:00:02Z"`, "was pruned")
	e.fails(`RECALL a AS OF k1`, "was pruned")
	e.has(`REGISTER AGENT bot`)
	fails(t, e.session("bot", true), `PRUNE HISTORY BEFORE "`+at+`"`, "cannot prune history")
}

// Pruning may change nothing but what was known before.
func TestPruningNeverChangesAnswers(t *testing.T) {
	total := 0
	for seed := range int64(25) {
		rng := rand.New(rand.NewSource(seed))
		a, b := setup(t), setup(t)
		branches, claims, open := []string{"main"}, []string{}, []string{"main"}
		var times []time.Time
		pick := func(s []string) string { return s[rng.Intn(len(s))] }
		step := func() {
			both(t, a, b, "USE BRANCH "+pick(open))
			id := "k1"
			if len(claims) > 0 {
				id = pick(claims)
			}
			word := func() string { return []string{"red", "green", "blue", "dark", "pale"}[rng.Intn(5)] }
			q := ""
			switch n := rng.Intn(20); {
			case n < 5:
				q = fmt.Sprintf(`REMEMBER s%d.%s = "%s %s"`, rng.Intn(4), word(), word(), word())
				if rng.Intn(3) == 0 {
					q += fmt.Sprintf(` EMBEDDING [%d, %d, 1]`, rng.Intn(5), rng.Intn(5))
				} else if len(claims) > 0 && rng.Intn(3) == 0 {
					q += " DERIVED FROM " + id
				}
			case n < 11:
				q = fmt.Sprintf(`REVISE %s TO "%s %s"`, id, word(), word())
				if rng.Intn(3) == 0 {
					q += fmt.Sprintf(` EMBEDDING [%d, %d, 1]`, rng.Intn(5), rng.Intn(5))
				}
			case n < 14:
				q = "CONFIRM " + id
			case n < 15:
				q = "INVALIDATE " + id + " AS WRONG"
			case n < 16:
				q = fmt.Sprintf(`REVISE %s CONFIDENCE 0.%d`, id, 1+rng.Intn(9))
			case n < 18 && len(branches) < 7:
				name := fmt.Sprintf("b%d", len(branches))
				q = "BRANCH " + name
				branches, open = append(branches, name), append(open, name)
			default:
				if len(open) > 1 {
					q = pick([]string{"MERGE " + open[len(open)-1] + " PREFER BRANCH", "MERGE " + open[len(open)-1] + " PREFER TARGET", "DISCARD BRANCH " + open[len(open)-1]})
					open = open[:len(open)-1]
				} else {
					q = "CONFIRM " + id
				}
			}
			b.now = a.now
			x, errA := a.s.Exec(q)
			y, errB := b.s.Exec(q)
			if errA != nil && strings.Contains(errA.Error(), ", column ") {
				t.Fatalf("%s\n%v", q, errA)
			}
			if fmt.Sprint(errA) != fmt.Sprint(errB) || text(x) != text(y) {
				t.Fatalf("seed %d: %s\n%v\n%s\n%v\n%s", seed, q, errA, text(x), errB, text(y))
			}
			if errA == nil && strings.HasPrefix(q, "REMEMBER") {
				claims = append(claims, strings.TrimSuffix(strings.Fields(text(x))[1], ":"))
			}
			times = append(times, a.now)
		}
		compare := func(from time.Time) {
			for _, br := range branches {
				both(t, a, b, "USE BRANCH "+br)
				both(t, a, b, `RECALL * INCLUDE ALL; RECALL * MATCHING "red"; RECALL * MATCHING "blue dark" INCLUDE ALL LIMIT 3; RECALL * NEAR [1, 2, 1]; INSPECT CONFLICTS; INSPECT SOURCES`)
				if br != "main" {
					both(t, a, b, "INSPECT MERGE "+br)
				}
				for range 5 {
					if at := times[rng.Intn(len(times))]; !at.Before(from) {
						both(t, a, b, `RECALL * INCLUDE ALL AS OF "`+at.Format(time.RFC3339)+`"`)
					}
					id := pick(claims)
					both(t, a, b, "WHY "+id)
					both(t, a, b, "IMPACT "+id)
				}
			}
			both(t, a, b, "INSPECT BRANCHES")
			do(t, b.s, "INSPECT DATABASE")
		}
		for range 70 {
			step()
		}
		for range 3 {
			at := times[rng.Intn(len(times))]
			out := do(t, b.s, `PRUNE HISTORY BEFORE "`+at.Format(time.RFC3339)+`"`)
			n := 0
			fmt.Sscanf(out, "removed %d", &n)
			total += n
			if n > 0 {
				compare(at)
			}
			for range 25 {
				step()
			}
			from, _ := latestPrune(b)
			compare(from)
		}
	}
	t.Log("removed", total, "versions")
	if total < 100 {
		t.Error("too little was pruned to mean anything")
	}
}

func latestPrune(e *env) (at time.Time, err error) {
	err = e.db.eng.View(func(tx *engine.Tx) error {
		at, _, err = kv.Get[time.Time](tx, kv.Meta, "history from")
		return err
	})
	return at, err
}

// Collections made before keys were short, and index entries that repeat the key, must go
// on working beside new ones.
func TestEarlierKeysAndEntries(t *testing.T) {
	for seed := range int64(4) {
		rng := rand.New(rand.NewSource(seed))
		a, b := setup(t), setup(t)
		both(t, a, b, `CREATE TABLE p (id INT PRIMARY KEY, name TEXT, d DECIMAL(9, 2)); CREATE TABLE q (id TEXT PRIMARY KEY, n INT, f FLOAT, ok BOOL, p INT REFERENCES p(id) ON DELETE CASCADE)`)
		early := func() {
			err := b.db.eng.Update(func(tx *engine.Tx) error {
				for _, name := range []string{"p", "q"} {
					s, _, err := kv.Get[map[string]any](tx, kv.Schemas, name)
					if err != nil || s["Format"] == nil {
						return fmt.Errorf("no format: %v", err)
					}
					delete(s, "Format")
					raw, _ := json.Marshal(s)
					if err := kv.PutBytes(tx, kv.Schemas, name, raw); err != nil {
						return err
					}
				}
				tx.ForgetShared()
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		early()
		both(t, a, b, `CREATE INDEX pn ON p (name, d); CREATE INDEX qn ON q (n, ok); CREATE INDEX qf ON q (f, n)`)
		num := func() int { return rng.Intn(600) - 300 }
		step := func() {
			switch rng.Intn(6) {
			case 0, 1:
				both(t, a, b, fmt.Sprintf(`INSERT INTO p {id: %d, name: "n%d", d: %d.%02d}`, num(), rng.Intn(9), num(), rng.Intn(100)))
			case 2, 3:
				both(t, a, b, fmt.Sprintf(`INSERT INTO q {id: "q%d", n: %d, f: %d.5, ok: %t, p: %d}`, rng.Intn(400), num(), num(), rng.Intn(2) == 0, num()))
			case 4:
				both(t, a, b, fmt.Sprintf(`UPDATE q SET n = %d, f = NULL WHERE n > %d AND n < %d`, num(), num(), num()))
			case 5:
				both(t, a, b, fmt.Sprintf(`REMOVE FROM p WHERE id = %d`, num()))
			}
		}
		for range 300 {
			step()
		}
		// Make every entry repeat its key, as before data format 2.
		err := b.db.eng.Update(func(tx *engine.Tx) error {
			c, err := tx.Collection("idx/p\x00pn")
			if err != nil {
				return err
			}
			return c.Scan(nil, nil, func(k, _ []byte) error { return c.Put(k, k[len(k)-9:]) })
		})
		if err != nil {
			t.Fatal(err)
		}
		for i := range 300 {
			step()
			if i%10 > 0 {
				continue
			}
			both(t, a, b, fmt.Sprintf(`FIND RECORDS IN p WHERE name = "n%d" AND d > %d; FIND RECORDS IN q WHERE n = %d; FIND RECORDS IN q WHERE n >= %d AND n < %d; FIND RECORDS IN q WHERE f < %d; FIND RECORDS IN q WHERE n IS NULL; FIND id, p.name IN q WHERE p.name = "n1"; FIND q.id, p.d IN q JOIN p ON p.id = q.n; FIND RECORDS IN p WHERE id > %d AND id <= %d`,
				rng.Intn(9), num(), num(), num(), num(), num(), num(), num()))
			do(t, a.s, "INSPECT DATABASE")
			do(t, b.s, "INSPECT DATABASE")
			if i != 150 {
				continue
			}
			// From here on, the earlier collections have the keys of new ones. While a
			// branch has records of its own, they are left alone.
			left := func() (n int) {
				if err := shorten(b.db.eng); err != nil {
					t.Fatal(err)
				}
				_ = b.db.eng.View(func(tx *engine.Tx) error {
					names, err := record.Earlier(tx)
					n = len(names)
					return err
				})
				return n
			}
			keys := func() (n int) {
				_ = b.db.eng.View(func(tx *engine.Tx) error {
					for _, name := range []string{"rec/p", "idx/p\x00pn", "idx/q\x00qn"} {
						c, err := tx.Collection(name)
						if err != nil {
							t.Fatal(err)
						}
						_ = c.Scan(nil, nil, func(k, _ []byte) error { n += len(k); return nil })
					}
					return nil
				})
				return n
			}
			was := keys()
			both(t, a, b, `BRANCH x; UPDATE p SET name = "here" WHERE id > 0; USE BRANCH main`)
			if left(); keys() != was {
				t.Fatal("keys changed under a branch")
			}
			both(t, a, b, `FIND RECORDS IN p; USE BRANCH x; FIND RECORDS IN p; USE BRANCH main; DISCARD BRANCH x`)
			if n := left(); n != 0 || keys() >= was {
				t.Fatalf("%d collections left, keys took %d bytes and now %d", n, was, keys())
			}
			both(t, a, b, `FIND RECORDS IN p; FIND RECORDS IN q`)
		}
	}
}

func TestCompactKeepsEverything(t *testing.T) {
	mem := vfs.NewMem()
	o := Options{Engine: engine.Options{FS: mem}}
	run := func(q string) string {
		db, err := Open("/db", o)
		if err != nil {
			t.Fatal(err)
		}
		s, err := db.Session("user", false)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { s.Close(); db.Close() }()
		return do(t, s, q)
	}
	var fill strings.Builder
	fill.WriteString(`CREATE TABLE p (id INT PRIMARY KEY, name TEXT); CREATE INDEX n ON p (name);`)
	for i := range 500 {
		fmt.Fprintf(&fill, `INSERT INTO p {id: %d, name: "name %d"}; REMEMBER s%d.a HAS "thing %d";`, i*7919%500, i%50, i%20, i)
	}
	run(fill.String() + `CREATE TABLE gone (id INT PRIMARY KEY, t TEXT); INSERT INTO gone (id, t) VALUES (1, "` + strings.Repeat("x", 50000) + `"); DROP TABLE gone; BRANCH x; UPDATE p SET name = "x" WHERE id < 100; REMEMBER s1.b = 2`)
	all := `RECALL * INCLUDE ALL LIMIT 1000; FIND RECORDS IN p; FIND RECORDS IN p WHERE name = "name 7"; INSPECT BRANCHES; USE BRANCH x; RECALL s1; FIND RECORDS IN p WHERE name = "x"; INSPECT MERGE x`
	want := run(all)
	before, after, err := Compact("/db", o)
	if err != nil || after >= before {
		t.Fatal(before, after, err)
	}
	if got := run(all); got != want {
		t.Errorf("answers changed after compacting\n%s\n---\n%s", want, got)
	}
	if out := run("INSPECT DATABASE; MERGE x; INSPECT DATABASE"); strings.Count(out, "intact") != 2 {
		t.Error(out)
	}
}
