package aurex

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/record"
)

const shop = `
	CREATE COLLECTION regions WITH SCHEMA {code: TEXT PRIMARY KEY, name: TEXT};
	CREATE COLLECTION customers WITH SCHEMA {id: INT PRIMARY KEY, name: TEXT, region: TEXT REFERENCES regions ON REMOVE SET NULL, tier: INT};
	CREATE COLLECTION orders WITH SCHEMA {id: INT PRIMARY KEY, customer: INT NOT NULL REFERENCES customers, total: FLOAT, paid: BOOL, note: TEXT};
	CREATE COLLECTION items WITH SCHEMA {id: INT PRIMARY KEY, "order": INT REFERENCES orders ON REMOVE CASCADE, parent: INT REFERENCES items ON REMOVE CASCADE};
	INSERT INTO regions {code: "eu", name: "Europe"}, {code: "us", name: "America"};
	INSERT INTO customers {id: 1, name: "Acme", region: "eu", tier: 1}, {id: 2, name: "Beta", region: "us"}, {id: 3, name: "Gone"};
	INSERT INTO orders {id: 10, customer: 1, total: 5}, {id: 11, customer: 2, total: 7}, {id: 12, customer: 1, total: 9};
	INSERT INTO items {id: 2, "order": 10, parent: 1}, {id: 1, "order": 11}, {id: 3, parent: 2};`

func TestReferences(t *testing.T) {
	e := setup(t)
	e.has(shop)
	e.has(`FIND id, customer.name, customer.region.name IN orders WHERE customer.region.code = "eu" ORDER BY total DESC`,
		"12 Acme Europe\n10 Acme Europe\n2 records")
	e.has(`FIND name IN customers WHERE region.name IS NULL`, "Gone", "!Acme")
	e.has(`FIND name, region.name IN customers ORDER BY region.name DESC LIMIT 2 OFFSET 1`, "Beta America\nGone <nil>\n")
	// The same with an index on the other side, which has no entry for "no region".
	e.has(`CREATE INDEX n ON regions (name); FIND name IN customers WHERE region.name IS NULL; DROP INDEX n ON regions`, "Gone", "!Acme")
	for q, want := range map[string]string{
		`INSERT INTO orders {id: 13, customer: 99}`:                                        "customers(99) does not exist",
		`INSERT INTO orders {id: 13}`:                                                      "customer needs a value",
		`UPDATE orders SET customer = 98 WHERE id = 10`:                                    "customers(98) does not exist",
		`REMOVE FROM customers WHERE id = 1`:                                               "customers(1) cannot be removed: orders(10) refers to it through customer",
		`DROP COLLECTION customers`:                                                        "orders.customer refers to customers; drop orders first",
		`DROP INDEX "customer reference" ON orders`:                                        "cannot be dropped",
		`FIND total.x IN orders`:                                                           "does not refer to another collection",
		`FIND customer.nme IN orders`:                                                      "collection customers has no field nme",
		`FIND id IN orders WHERE customer.tier = "x"`:                                      "cannot hold",
		`UPDATE orders SET customer.name = "x" ALL`:                                        "expected =",
		`CREATE COLLECTION z WITH SCHEMA {id: INT PRIMARY KEY, r: INT REFERENCES regions}`: "is INT but the primary key of regions is TEXT",
		`CREATE COLLECTION z WITH SCHEMA {id: INT PRIMARY KEY, r: INT REFERENCES nope}`:    "nope does not exist",
		`CREATE COLLECTION z WITH SCHEMA {id: INT PRIMARY KEY, r: TEXT NOT NULL REFERENCES regions ON REMOVE SET NULL}`: "both required",
	} {
		e.fails(q, want)
	}
	// Item 2 goes with the order, and item 3 with item 2; item 1 stays.
	e.has(`REMOVE FROM orders WHERE id = 10; FIND id IN items; INSPECT DATABASE`, "removed 1 record", "also removed 2 records", "1\n1 record", "intact")
	e.has(`REMOVE FROM regions WHERE code = "eu"; FIND region IN customers WHERE id = 1`, "cleared the reference in 1 record", "<nil>")
	// A cycle, and removing both ends at once.
	e.has(`INSERT INTO items {id: 8, parent: 9}, {id: 9, parent: 8}; REMOVE FROM items WHERE id = 8; FIND id IN items`, "1\n1 record")
	e.has(`REMOVE FROM orders WHERE customer.name = "Acme"; REMOVE FROM customers WHERE id = 1; INSPECT DATABASE`, "intact")
	e.has(`DROP COLLECTION items; DROP COLLECTION orders; DROP COLLECTION customers; INSPECT COLLECTIONS; INSPECT DATABASE`, "regions", "!REFERENCES", "intact")
}

func TestUniqueIndexes(t *testing.T) {
	e := setup(t)
	long := strings.Repeat("x", 300)
	e.has(`CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, a: TEXT, b: INT};
		INSERT INTO c {id: 1, a: "x", b: 1}, {id: 2, a: "x", b: 2}, {id: 3, a: "x"}, {id: 4, a: "x"}`)
	e.fails(`CREATE UNIQUE INDEX u ON c (a)`, `c(2) and c(1) have the same a = "x"`)
	e.has(`CREATE UNIQUE INDEX u ON c (a, b); INSPECT COLLECTIONS`, "UNIQUE u (a, b)")
	e.fails(`INSERT INTO c {id: 5, a: "x", b: 2}`, "must be unique")
	e.fails(`UPDATE c SET b = 1 WHERE id = 2`, "must be unique")
	e.has(`INSERT INTO c {id: 5, a: "` + long + `1", b: 1}, {id: 6, a: "` + long + `2", b: 1}`) // same indexed part
	e.fails(`INSERT INTO c {id: 7, a: "`+long+`2", b: 1}`, "c(6) and c(7)")
	e.has(`FIND id IN c WHERE a = "`+long+`2"`, "6\n1 record")
	e.fails(`CREATE INDEX u ON c (b)`, "already has")
	e.fails(`CREATE INDEX v ON c (b, b)`, "given twice")
	e.fails(`CREATE INDEX v ON c (z)`, "no field z")
	e.has(`DROP INDEX u ON c; INSERT INTO c {id: 7, a: "x", b: 1}; INSPECT DATABASE`, "intact")
	e.fails(`DROP INDEX u ON c`, "no index named u")
	e.fails(`BRANCH b; CREATE INDEX v ON c (b)`, "only from main")
}

func TestClaimsRestOnRecords(t *testing.T) {
	e := setup(t)
	e.has(shop)
	e.has(`REMEMBER acme.health = "good" DERIVED FROM customers(1), orders(10)`, "k1", "inference")
	e.has(`DECIDE "extend credit" BECAUSE k1, customers(1)`, "k2")
	e.has(`WHY k2`, `customers(1)`, `name: "Acme"`, "unchanged")
	e.has(`IMPACT customers(1)`, "k1", "k2", "2 claims rest on customers(1), including 1 decision")
	e.has(`UPDATE customers SET tier = 5 WHERE id = 2`, "!stale")
	e.has(`UPDATE customers SET tier = 1 WHERE id = 1`, "!stale") // nothing really changed
	e.has(`UPDATE customers SET tier = 3 WHERE id = 1`, "now stale: k1, k2")
	e.has(`RECALL acme INCLUDE STALE`, "stale: customers(1) was changed")
	e.has(`RECALL acme AS OF k2`, "good", "!stale") // as it was then
	e.has(`VALIDATE k1; VALIDATE k2; RECALL acme`, "good", "!stale")
	e.has(`REMOVE FROM orders WHERE id = 10`, "now stale: k1, k2")
	e.has(`WHY k1`, "orders(10) was removed", "removed")
	e.fails(`VALIDATE k1`, "no such record")
	e.has(`REVISE k1 TO "poor" DERIVED FROM customers(1); RECALL acme; IMPACT orders(10)`, "poor", "0 claims rest")
	e.fails(`REMEMBER a.b = 1 DERIVED FROM customers(77)`, "customers(77)")
	e.fails(`REMEMBER a.b = 1 DERIVED FROM nope(1)`, "nope does not exist")
	e.fails(`REMEMBER a.b = 1 DERIVED FROM customers("x")`, "cannot hold")
	// On a branch, claims see the same records, and merging keeps the link.
	e.has(`BRANCH idea; REMEMBER beta.health = "ok" DERIVED FROM customers(2); MERGE idea; UPDATE customers SET tier = 9 WHERE id = 2`, "now stale: k")
	e.has(`DROP COLLECTION items; DROP COLLECTION orders; DROP COLLECTION customers; RECALL acme INCLUDE STALE`, "customers(1) was removed")
}

func TestExplain(t *testing.T) {
	e := setup(t)
	e.has(shop)
	e.has(`EXPLAIN FIND id IN orders WHERE id = 10`, "by primary key: id = 10", "!actual")
	e.has(`EXPLAIN FIND id IN orders WHERE id > 10 AND total > 1`, "primary key range", "3")
	e.has(`EXPLAIN FIND id IN customers WHERE tier = 1`, "read every record in customers", "CREATE INDEX by_tier ON customers (tier)")
	e.has(`EXPLAIN FIND id IN orders WHERE customer = 1`, "customer reference", "!CREATE INDEX")
	e.has(`EXPLAIN FIND id IN orders WHERE customer.name = "Acme"`, "CREATE INDEX by_name ON customers (name)")
	e.has(`CREATE INDEX n ON customers (name); EXPLAIN ANALYZE FIND id, customer.name IN orders WHERE customer.name = "Acme" ORDER BY total LIMIT 1`,
		"by index n", "for each of those customers", "sort by total", "keep 1", "follow customer")
	e.has(`EXPLAIN REMOVE FROM orders WHERE customer = 1; FIND id IN orders`, "3 records")
	e.fails(`EXPLAIN ANALYZE REMOVE FROM orders ALL`, "only with FIND, RECALL, TRACE and PATH")
	e.fails(`EXPLAIN REMEMBER a.b = 1`, "EXPLAIN works with")
	e.has(`REMEMBER a.b = "red fox"; REMEMBER a.c = "red hen"; REMEMBER z.z = 1`)
	e.has(`EXPLAIN RECALL a.b`, "look up claims about a.b", "!actual")
	e.has(`EXPLAIN ANALYZE RECALL * MATCHING "red fox" WHERE confidence > 0.1 LIMIT 1`, "containing fox or red", "confidence > 0.1", "until 1 are certain")
	e.has(`EXPLAIN RECALL *`, "check the header of every claim")
}

// A condition that rules little out must not hide a better route through a reference,
// nor the other way round.
func TestPlanThroughReferenceOrDirect(t *testing.T) {
	e := setup(t)
	var b strings.Builder
	b.WriteString(`CREATE COLLECTION customers WITH SCHEMA { id: INT PRIMARY KEY, name: TEXT };
		CREATE COLLECTION orders WITH SCHEMA { id: INT PRIMARY KEY, customer: INT REFERENCES customers };
		CREATE INDEX n ON customers (name); BEGIN;`)
	for i := range 100 {
		fmt.Fprintf(&b, `INSERT INTO customers {id: %d, name: "c%d"};`, i, i)
	}
	for i := range 1500 {
		fmt.Fprintf(&b, `INSERT INTO orders {id: %d, customer: %d};`, i, i%100)
	}
	e.has(b.String() + "COMMIT")
	e.has(`EXPLAIN FIND id IN orders WHERE customer.name = "c7" AND id < 5000`, "for each of those customers", "15", "!key range")
	e.has(`EXPLAIN FIND id IN orders WHERE customer.name = "c7" AND id < 300`, "for each of those customers", "!key range")
	e.has(`EXPLAIN FIND id IN orders WHERE customer.name = "c7" AND id < 9`, "key range", "!for each")
	e.has(`EXPLAIN FIND id IN orders WHERE customer.name > "c" AND id < 5000`, "key range", "!for each")
	e.has(`FIND id IN orders WHERE customer.name = "c7" AND id < 200`, "7", "107", "!207")
}

// A reference that leads to most of a collection is not followed backwards.
func TestPlanThroughReferenceToMany(t *testing.T) {
	e := setup(t)
	var c, o []string
	for i := range 100 {
		c = append(c, fmt.Sprintf(`{id: %d, tier: %d}`, i, min(i/10, 4)))
	}
	for i := range 6000 {
		o = append(o, fmt.Sprintf(`{id: %d, customer: %d}`, i, i%100))
	}
	e.has(`CREATE COLLECTION customers WITH SCHEMA { id: INT PRIMARY KEY, tier: INT };
		CREATE COLLECTION orders WITH SCHEMA { id: INT PRIMARY KEY, customer: INT REFERENCES customers };
		CREATE INDEX t ON customers (tier); INSERT INTO customers ` + strings.Join(c, ",") + `; INSERT INTO orders ` + strings.Join(o, ","))
	e.has(`EXPLAIN FIND id IN orders WHERE customer.tier = 1`, "for each of those customers", "600")
	e.has(`EXPLAIN FIND id IN orders WHERE customer.tier = 4`, "read every record in orders", "about 3", "!CREATE INDEX")
	// Here an index finds the customers, but they lead to too many orders.
	e.has(`EXPLAIN FIND id IN customers WHERE tier <= 2`, "by index t")
	e.has(`EXPLAIN FIND id IN orders WHERE customer.tier <= 2`, "read every record in orders", "about 1800")
	e.has(`FIND COUNT(*) IN orders WHERE customer.tier = 4`, "3600")
}

// The planner stops counting at record.Probe, but the plan must still read everything,
// and an index is used only if it leads to few enough records.
func TestIndexWithManyMatches(t *testing.T) {
	e := setup(t)
	var b strings.Builder
	b.WriteString(`CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, kind: TEXT, at: INT}; CREATE INDEX k ON c (kind); BEGIN;`)
	const n, some = 10 * record.Probe, record.Probe + 300
	for i := range n {
		kind := "most"
		if i%(n/some) == 0 && i/(n/some) < some {
			kind = "some"
		}
		fmt.Fprintf(&b, `INSERT INTO c {id: %d, kind: "%s", at: %d};`, i, kind, n-i)
	}
	e.has(b.String() + "COMMIT")
	count := func(kind string, want int) {
		t.Helper()
		rs, err := e.s.Exec(`FIND id IN c WHERE kind = "` + kind + `"`)
		if err != nil || len(rs[0].Rows) != want {
			t.Fatalf("found %d of %d: %v", len(rs[0].Rows), want, err)
		}
	}
	count("some", some)
	count("most", n-some)
	e.has(`EXPLAIN FIND id IN c WHERE kind = "some"`, "look up c by index k", "about 1")
	e.has(`EXPLAIN FIND id IN c WHERE kind = "most"`, "read every record in c, since index k leads to about ", "!CREATE INDEX")
	e.has(`EXPLAIN UPDATE c SET at = 1 WHERE kind = "most"`, "read every record")
	// A few of many are found soonest by reading in order, unless more is asked of them.
	e.has(`EXPLAIN FIND id IN c WHERE kind = "some" LIMIT 5`, "read every record")
	e.has(`EXPLAIN FIND id IN c WHERE kind = "some" ORDER BY at LIMIT 5`, "by index k")
	e.has(`EXPLAIN FIND id IN c WHERE kind = "some" AND at = 5 LIMIT 5`, "by index k")
	// A record in a primary key range costs less to reach than one through an index.
	e.has(`EXPLAIN FIND id IN c WHERE kind = "some" AND id < 3000`, "primary key range")
	e.has(`EXPLAIN FIND id IN c WHERE kind = "some" AND id < 9000`, "by index k")
}

// Statements see changes to indexes made earlier in their transaction.
func TestSchemaChangesWithinTransaction(t *testing.T) {
	e := setup(t)
	e.has(`CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, kind: TEXT}`)
	e.has(`BEGIN; INSERT INTO c {id: 1, kind: "x"}; CREATE INDEX k ON c (kind); INSERT INTO c {id: 2, kind: "x"}; COMMIT`)
	e.has(`EXPLAIN FIND id IN c WHERE kind = "x"`, "by index")
	e.has(`FIND id IN c WHERE kind = "x"`, "1", "2")
	e.has(`BEGIN; FIND id IN c WHERE kind = "x"; DROP INDEX k ON c; INSERT INTO c {id: 3, kind: "x"}; FIND id IN c WHERE kind = "x"; COMMIT`, "3")
	e.has(`BEGIN; INSERT INTO c {id: 4, kind: "x"}; DROP COLLECTION c; CREATE COLLECTION c WITH SCHEMA {kind: TEXT PRIMARY KEY, size: INT};
		INSERT INTO c {kind: "new", size: 5}; COMMIT`)
	e.has(`FIND RECORDS IN c`, "new", "5", "!x")
}

// Whatever indexes there are, the same statements give the same answers in the
// same order, and fail in the same cases.
func TestIndexesNeverChangeResults(t *testing.T) {
	plans := map[string]int{}
	rows := 0
	for seed := range int64(12) {
		r := rand.New(rand.NewSource(seed))
		plain, indexed := setup(t), setup(t)
		both := func(q string) {
			t.Helper()
			a, errA := plain.s.Exec(q)
			b, errB := indexed.s.Exec(q)
			if (errA == nil) != (errB == nil) {
				t.Fatalf("seed %d: %s\nwithout indexes: %v\nwith: %v", seed, q, errA, errB)
			}
			if errA == nil && !reflect.DeepEqual(a, b) {
				t.Fatalf("seed %d: %s\nwithout indexes:\n%s\nwith:\n%s", seed, q, text(a), text(b))
			}
			if errA == nil && strings.HasPrefix(q, "FIND") {
				rows += len(a[0].Rows)
			}
		}
		both(shop)
		do(t, indexed.s, `CREATE INDEX a ON orders (total); CREATE INDEX b ON orders (paid, total); CREATE INDEX c ON orders (note, id);
			CREATE INDEX d ON customers (tier, name); CREATE INDEX e ON customers (name); CREATE INDEX f ON regions (name)`)
		texts := []string{`"a"`, `"ab"`, `"b"`, `""`, `"é"`, `"` + strings.Repeat("ab", 80) + `"`, `"` + strings.Repeat("ab", 80) + `c"`}
		pick := func(s ...string) string { return s[r.Intn(len(s))] }
		num := func() string { return pick("-2.5", "-1", "0", "-0.0", "0.5", "1", "2", "3", "1e300") }
		id := func() int { return r.Intn(40) - 5 }
		cmp := func() string { return pick("=", "=", "=", "<", "<=", ">", ">=", "!=") }
		var cond func(depth int) string
		cond = func(depth int) string {
			if depth > 0 && r.Intn(2) == 0 {
				return cond(depth-1) + pick(" AND ", " AND ", " AND ", " OR ") + cond(depth-1)
			}
			switch r.Intn(11) {
			case 0:
				return fmt.Sprintf("id %s %d", cmp(), id())
			case 1:
				return fmt.Sprintf("customer %s %d", cmp(), id())
			case 2:
				return "paid = " + pick("TRUE", "FALSE")
			case 3:
				return "note " + cmp() + " " + pick(texts...)
			case 4:
				return "customer.tier " + cmp() + " " + num()
			case 5:
				return "customer.name " + cmp() + " " + pick(texts...)
			case 6:
				return "customer.region.name = " + pick(`"Europe"`, `"America"`, `"x"`)
			case 7:
				return pick("total", "paid", "note", "customer.region", "customer.tier") + pick(" IS NULL", " IS NOT NULL")
			case 8:
				return "NOT (" + cond(0) + ")"
			case 9:
				return "total BETWEEN " + num() + " AND " + num()
			default:
				return "total " + cmp() + " " + num()
			}
		}
		for range 250 {
			switch r.Intn(9) {
			case 0:
				both(fmt.Sprintf(`INSERT INTO customers {id: %d, name: %s, region: %s, tier: %s}`, id(), pick(texts...), pick(`"eu"`, `"us"`, "NULL"), pick("1", "2", "0", "NULL")))
			case 1, 2, 3:
				both(fmt.Sprintf(`INSERT INTO orders {id: %d, customer: %d, total: %s, paid: %s, note: %s}`, id(), id(), pick(num(), "NULL"), pick("TRUE", "FALSE", "NULL"), pick(pick(texts...), "NULL")))
			case 4:
				both(fmt.Sprintf(`UPDATE orders SET %s WHERE %s`, pick("total = "+num(), "note = "+pick(texts...), "paid = NULL", fmt.Sprint("customer = ", id())), cond(1)))
			case 5:
				both(fmt.Sprintf(`REMOVE FROM %s WHERE id = %d`, pick("orders", "customers"), id()))
			default:
				q := `FIND id, total, customer.name, customer.region.name IN orders WHERE ` + cond(2)
				if r.Intn(4) == 0 {
					q = `FIND customer.name, COUNT(*), SUM(total) IN orders WHERE ` + cond(2) + ` GROUP BY customer.name`
				} else if r.Intn(2) == 0 {
					q += " ORDER BY " + pick("total", "customer.name", "note") + pick("", " DESC")
				}
				if r.Intn(3) == 0 {
					q += " LIMIT 2" + pick("", " OFFSET 1")
				}
				both(q)
				how := do(t, indexed.s, "EXPLAIN "+q)
				for _, k := range []string{"primary key:", "key range", "for each of those", "by index a", "by index b", "by index c", "by customer", "read every"} {
					if strings.Contains(how, k) {
						plans[k]++
					}
				}
			}
		}
		both(`FIND RECORDS IN orders; FIND RECORDS IN customers`)
		plain.has(`INSPECT DATABASE`, "intact")
		indexed.has(`INSPECT DATABASE`, "intact")
	}
	t.Logf("%d rows; plans used: %v", rows, plans)
	if rows < 1000 || len(plans) < 7 {
		t.Fatal("this tested too little")
	}
}

func BenchmarkFind(b *testing.B) {
	db, err := Open(b.TempDir(), Options{})
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	s, _ := db.Session("user", false)
	do(b, s, `CREATE COLLECTION customers WITH SCHEMA {id: INT PRIMARY KEY, name: TEXT};
		CREATE COLLECTION orders WITH SCHEMA {id: INT PRIMARY KEY, customer: INT REFERENCES customers, status: TEXT, half: INT}`)
	const n = 20_000
	for i := 0; i < n; i += 1000 {
		var c, o []string
		for j := i; j < i+1000; j++ {
			if j%10 == 0 {
				c = append(c, fmt.Sprintf(`{id: %d, name: "customer %d"}`, j/10, j/10))
			}
			o = append(o, fmt.Sprintf(`{id: %d, customer: %d, status: "s%d", half: %d}`, j, j/10, j%2000, j%2))
		}
		do(b, s, `BEGIN; INSERT INTO customers `+strings.Join(c, ",")+`; INSERT INTO orders `+strings.Join(o, ",")+`; COMMIT`)
	}
	run := func(name, q string) {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				do(b, s, q)
			}
		})
	}
	const one, half, joined = `FIND id IN orders WHERE status = "s77"`, `FIND id IN orders WHERE half = 1`, `FIND id, customer.name IN orders WHERE customer.name = "customer 77"`
	run("OneOf2000/scan", one)
	run("HalfOfAll/scan", half)
	run("Join/scan", joined)
	do(b, s, `CREATE INDEX a ON orders (status); CREATE INDEX b ON orders (half); CREATE INDEX c ON customers (name)`)
	run("OneOf2000/index", one)
	run("HalfOfAll/index", half)
	run("Join/index", joined)
}
