package aurex

import (
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

func TestRecordsOnBranches(t *testing.T) {
	e := setup(t)
	e.has(shop)
	e.has(`BRANCH idea; UPDATE customers SET tier = 5 WHERE id = 1; INSERT INTO orders {id: 20, customer: 3, total: 1}; REMOVE FROM orders WHERE id = 11`, "updated 1 record")
	e.has(`FIND id, customer.tier IN orders`, "10 5\n12 5\n20 <nil>\n3 records")
	e.has(`FIND o.id, c.name IN orders AS o JOIN customers AS c ON c.id = o.customer WHERE c.tier = 5`, "10 Acme\n12 Acme\n2 records")
	e.has(`USE BRANCH main; FIND id, customer.tier IN orders`, "10 1\n11 <nil>\n12 1\n3 records")
	// What main does later is not seen, even through an index.
	e.has(`UPDATE customers SET name = "Acme Ltd" WHERE id = 1; INSERT INTO orders {id: 30, customer: 1}; REMOVE FROM customers WHERE id = 3; UPDATE orders SET customer = 2 WHERE id = 12`)
	e.has(`USE BRANCH idea; FIND id, customer.name IN orders WHERE customer = 1`, "10 Acme\n12 Acme\n2 records")
	e.has(`FIND COUNT(*) IN customers; INSPECT DATABASE`, "3\n1 record", "intact")
	e.has(`INSPECT MERGE idea`, "customers(1)", "tier: 1 -> 5", "orders(20)", "added", "orders(11)", "removed", "and 6 records would be merged")
	// Order 20 is for a customer that main has removed.
	e.fails(`MERGE idea`, "merge stopped", "customers(3) does not exist")
	e.has(`UPDATE orders SET customer = 2 WHERE id = 20; MERGE idea`, "and 6 records from idea into main")
	e.has(`FIND id, name, tier IN customers`, "1 Acme Ltd 5\n2 Beta <nil>\n2 records") // each side changed another field
	e.has(`FIND id, customer IN orders; INSPECT DATABASE`, "10 1\n12 2\n20 2\n30 1\n4 records", "intact")
	e.fails(`USE BRANCH idea; FIND RECORDS IN orders`, "idea is merged")

	e.has(`USE BRANCH main; BRANCH x; UPDATE customers SET tier = 7 WHERE id = 1; REMOVE FROM orders WHERE id = 30; USE BRANCH main; UPDATE customers SET tier = 8, name = "A" WHERE id = 1; UPDATE orders SET total = 3 WHERE id = 30`)
	e.fails(`MERGE x`, "tier is 7 on x and 8 on main", "orders(30) was removed on x and changed on main", "PREFER BRANCH")
	e.has(`BEGIN; MERGE x PREFER TARGET; FIND RECORDS IN customers WHERE id = 1; FIND COUNT(*) IN orders; ROLLBACK`, "1 A eu 8", "4\n", "kept what main has")
	e.has(`MERGE x PREFER BRANCH; FIND RECORDS IN customers WHERE id = 1; FIND COUNT(*) IN orders`, "1 A eu 7", "3\n1 record")

	// Knowledge that rests on records follows them.
	e.has(`REMEMBER acme.health = "good" DERIVED FROM customers(1); BRANCH y; UPDATE customers SET tier = 1 WHERE id = 1; RECALL acme INCLUDE STALE`, "stale: customers(1) was changed")
	e.has(`USE BRANCH main; RECALL acme`, "good", "!stale")
	e.has(`MERGE y`, "now stale: k")
	// Definitions are shared, so they wait for branches that have their own records.
	e.has(`BRANCH z; UPDATE customers SET tier = 2 WHERE id = 1`)
	e.fails(`CREATE INDEX i ON customers (tier)`, "only from main")
	e.fails(`USE BRANCH main; ALTER COLLECTION customers DROP FIELD tier`, "until that branch is merged or discarded")
	e.has(`CREATE INDEX i ON orders (total); DISCARD BRANCH z; ALTER COLLECTION customers DROP FIELD tier; INSPECT DATABASE`, "intact")

	// A branch that changed no records does not stand in the way.
	e.has(`BRANCH calm; USE BRANCH main; UPDATE orders SET total = 4 WHERE id = 20; USE BRANCH calm; FIND total IN orders WHERE id = 20`, "1\n1 record")
	e.has(`USE BRANCH main; ALTER COLLECTION orders ADD FIELD extra: INT; USE BRANCH calm; FIND total IN orders WHERE id = 20; INSPECT DATABASE; USE BRANCH main`, "4\n1 record", "intact")
	e.has(`DISCARD BRANCH calm`)

	// Sandboxed agents can try things out.
	e.has(`REGISTER AGENT bot SANDBOXED`)
	bot := e.session("bot", true)
	fails(t, bot, `UPDATE orders SET total = 1 ALL`, "can change only branches it created")
	do(t, bot, `BRANCH trial; UPDATE orders SET total = 100 ALL`)
	fails(t, bot, `MERGE trial`, "can change only branches it created")
	fails(t, bot, `CREATE TABLE q (id INT PRIMARY KEY)`, "cannot change collections")
	e.has(`FIND total IN orders WHERE id = 20; MERGE trial; FIND SUM(total) IN orders`, "300")

	names := 0
	_ = e.db.eng.View(func(tx *engine.Tx) error {
		all, err := tx.Collections()
		for _, n := range all {
			if strings.HasPrefix(n, "brn/") || strings.HasPrefix(n, "chg/") {
				names++
			}
		}
		return err
	})
	if names != 0 {
		t.Errorf("%d collections of closed branches are left", names)
	}
}

// Branches of records behave like copies that are compared field by field when merged.
func TestRecordBranchesAgainstModel(t *testing.T) {
	type row [3]any // p: code, a, b; c: p, n, nil
	type state struct{ p, c map[int]row }
	clone := func(s state) state { return state{maps.Clone(s.p), maps.Clone(s.c)} }
	sound := func(s state) bool {
		codes := map[any]bool{}
		for _, r := range s.p {
			if r[0] != nil && codes[r[0]] {
				return false
			}
			codes[r[0]] = true
		}
		for _, r := range s.c {
			if _, ok := s.p[r0(r[0])]; r[0] != nil && !ok {
				return false
			}
		}
		return true
	}
	type branch struct {
		parent    string
		base, now state
	}
	counts := map[string]int{}
	for seed := range int64(25) {
		r := rand.New(rand.NewSource(seed))
		e := setup(t)
		e.has(`CREATE COLLECTION p WITH SCHEMA {id: INT PRIMARY KEY, code: INT, a: INT, b: INT}; CREATE UNIQUE INDEX u ON p (code);
			CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, p: INT REFERENCES p, n: INT}; CREATE INDEX i ON c (n, p)`)
		all := map[string]*branch{"main": {now: state{map[int]row{}, map[int]row{}}}}
		made := 0
		val := func(n int) any {
			if r.Intn(6) == 0 {
				return nil
			}
			return r.Intn(n)
		}
		lit := func(v any) string {
			if v == nil {
				return "NULL"
			}
			return fmt.Sprint(v)
		}
		show := func(s state, table string) string {
			var b strings.Builder
			m := s.p
			if table == "c" {
				m = s.c
			}
			for _, id := range slices.Sorted(maps.Keys(m)) {
				x := m[id]
				if table == "p" {
					fmt.Fprintf(&b, "%d %v %v %v\n", id, x[0], x[1], x[2])
				} else {
					fmt.Fprintf(&b, "%d %v %v\n", id, x[0], x[1])
				}
			}
			return b.String()
		}
		for range 250 {
			names := slices.Sorted(maps.Keys(all))
			name := names[r.Intn(len(names))]
			b := all[name]
			next, op := clone(b.now), ""
			id := r.Intn(12)
			legal := true
			switch k := r.Intn(12); {
			case k < 2:
				x := row{val(20), val(4), val(4)}
				_, dup := next.p[id]
				legal, next.p[id] = !dup, x
				op = fmt.Sprintf(`INSERT INTO p {id: %d, code: %s, a: %s, b: %s}`, id, lit(x[0]), lit(x[1]), lit(x[2]))
			case k < 4:
				f, v := r.Intn(3), val(20)
				if x, ok := next.p[id]; ok {
					x[f] = v
					next.p[id] = x
				}
				op = fmt.Sprintf(`UPDATE p SET %s = %s WHERE id = %d`, []string{"code", "a", "b"}[f], lit(v), id)
			case k == 4:
				delete(next.p, id)
				op = fmt.Sprintf(`REMOVE FROM p WHERE id = %d`, id)
			case k == 5:
				x := row{val(12), val(4)}
				_, dup := next.c[id]
				legal, next.c[id] = !dup, x
				op = fmt.Sprintf(`INSERT INTO c {id: %d, p: %s, n: %s}`, id, lit(x[0]), lit(x[1]))
			case k == 6:
				n, v := r.Intn(4), val(4)
				for i, x := range next.c {
					if x[1] == n {
						x[1] = v
						next.c[i] = x
					}
				}
				op = fmt.Sprintf(`UPDATE c SET n = %s WHERE n = %d`, lit(v), n)
			case k == 7:
				delete(next.c, id)
				op = fmt.Sprintf(`REMOVE FROM c WHERE id = %d`, id)
			case k == 8 && len(all) < 6:
				made++
				kid := fmt.Sprintf("b%d", made)
				all[kid] = &branch{name, clone(b.now), clone(b.now)}
				e.has(fmt.Sprintf(`BRANCH %s FROM %s`, kid, name))
				continue
			case k >= 10 && name != "main":
				if slices.ContainsFunc(names, func(n string) bool { return all[n].parent == name }) {
					e.fails(`DISCARD BRANCH `+name, "still has an open branch")
					continue
				}
				if r.Intn(5) == 0 {
					e.has(`DISCARD BRANCH ` + name)
					delete(all, name)
					counts["discarded"]++
					continue
				}
				prefer := []string{"", "", " PREFER BRANCH", " PREFER TARGET"}[r.Intn(4)]
				to := all[b.parent]
				out, conflict := clone(to.now), false
				merge := func(base, mine, theirs, out map[int]row, width int) {
					for id := range 12 {
						o, ob := base[id]
						m, om := mine[id]
						h, oh := theirs[id]
						switch {
						case ob == om && o == m, om == oh && m == h:
						case ob == oh && o == h:
							if delete(out, id); om {
								out[id] = m
							}
						case ob && om && oh:
							for f := range width {
								if m[f] == o[f] || m[f] == h[f] {
									continue
								}
								if h[f] != o[f] {
									conflict = true
									if prefer != " PREFER BRANCH" {
										continue
									}
								}
								h[f] = m[f]
							}
							out[id] = h
						default:
							conflict = true
							if prefer == " PREFER BRANCH" {
								if delete(out, id); om {
									out[id] = m
								}
							}
						}
					}
				}
				merge(b.base.p, b.now.p, to.now.p, out.p, 3)
				merge(b.base.c, b.now.c, to.now.c, out.c, 2)
				q := `MERGE ` + name + prefer
				switch {
				case conflict && prefer == "":
					e.fails(q, "conflict")
					counts["conflicts"]++
				case !sound(out):
					e.fails(q, "merge stopped")
					counts["unsound"]++
				default:
					e.has(q, "merged")
					to.now = out
					delete(all, name)
					counts["merged"+prefer]++
				}
				continue
			default:
				continue
			}
			_, err := e.s.Exec("USE BRANCH " + name + ";" + op)
			if want := legal && sound(next); (err == nil) != want {
				t.Fatalf("seed %d on %s: %s: got %v, want success %v", seed, name, op, err, want)
			} else if want {
				b.now = next
			}
			for n, b := range all {
				do(t, e.s, "USE BRANCH "+n)
				for _, c := range []string{"p", "c"} {
					want := show(b.now, c)
					if got := do(t, e.s, "FIND RECORDS IN "+c); !strings.HasPrefix(got, want) || strings.Count(got, "\n") != strings.Count(want, "\n")+1 && len(want) > 0 {
						t.Fatalf("seed %d after %s on %s: %s on %s:\n%swant\n%s", seed, op, name, c, n, got, want)
					}
				}
				// Through an index.
				k, want := r.Intn(4), 0
				for _, x := range b.now.c {
					if x[1] == k {
						want++
					}
				}
				rs, err := e.s.Exec(fmt.Sprintf("FIND id IN c WHERE n = %d", k))
				if err != nil || len(rs[0].Rows) != want {
					t.Fatalf("seed %d: %d with n = %d on %s, want %d: %v", seed, len(rs[0].Rows), k, n, want, err)
				}
			}
		}
		e.has(`INSPECT DATABASE`, "intact")
	}
	t.Log(counts)
	if len(counts) < 6 {
		t.Fatal("this tested too little")
	}
}

func r0(v any) int {
	if v == nil {
		return -1
	}
	return v.(int)
}

// A power cut during a merge leaves all of it or none.
func TestCrashDuringRecordMerge(t *testing.T) {
	small := func(fs vfs.FS) Options {
		return Options{Engine: engine.Options{FS: fs, PageSize: 4096, CachePages: 16, CheckpointBytes: 60 << 10}}
	}
	for cut := 1; ; cut++ {
		mem := vfs.NewMem()
		db, err := Open("/db", small(mem))
		if err != nil {
			t.Fatal(err)
		}
		s, _ := db.Session("user", false)
		do(t, s, `CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, n: INT}; CREATE INDEX i ON c (n);
			INSERT INTO c {id: 1, n: 1}, {id: 2, n: 1}, {id: 3, n: 1}; BRANCH b; UPDATE c SET n = 2 ALL; REMEMBER a.b = 2; USE BRANCH main`)
		mem.CrashAt(cut)
		_, failed := s.Exec(`MERGE b`)
		db.Close()
		db, err = Open("/db", small(mem.AfterCrash(rand.New(rand.NewSource(int64(cut))))))
		if err != nil {
			t.Fatal(err)
		}
		s, _ = db.Session("user", false)
		got := do(t, s, `FIND n, COUNT(*) IN c GROUP BY n; INSPECT DATABASE; RECALL a`)
		if (!strings.Contains(got, "1 3\n") || strings.Contains(got, "a.b = 2")) && (!strings.Contains(got, "2 3\n") || !strings.Contains(got, "a.b = 2")) {
			t.Fatalf("cut at %d:\n%s", cut, got)
		}
		db.Close()
		if failed == nil {
			return
		}
	}
}
