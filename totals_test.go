package aurex

import (
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestTotals(t *testing.T) {
	e := setup(t)
	e.has(shop)
	e.has(`INSERT INTO orders {id: 13, customer: 3}, {id: 14, customer: 2, total: 1}`)
	e.has(`FIND customer.name, COUNT(*), COUNT(total) AS priced, SUM(total) AS sales, AVG(total), MIN(total), MAX(id) IN orders GROUP BY customer.name`,
		"Acme 2 2 14 7 5 12\nBeta 2 2 8 4 1 14\nGone 1 0 <nil> <nil> <nil> 13\n3 records")
	e.has(`FIND customer.region.name, SUM(total) AS sales IN orders GROUP BY customer.region.name ORDER BY sales DESC`, "Europe 14\nAmerica 8\n<nil> <nil>\n")
	e.has(`FIND customer.name AS who IN orders GROUP BY customer.name HAVING COUNT(*) > 1 AND who != "Beta"`, "Acme\n1 record")
	e.has(`FIND COUNT(*) IN orders WHERE total > 5 LIMIT 1`, "2\n1 record") // LIMIT is on the results
	e.has(`FIND COUNT(*), SUM(total), COUNT(DISTINCT customer.region) IN orders WHERE id = 99`, "0 <nil> 0\n1 record")
	e.has(`FIND customer, COUNT(*) IN orders WHERE id = 99 GROUP BY customer`, "0 records")
	e.has(`FIND COUNT(DISTINCT customer.region), COUNT(DISTINCT paid) IN orders`, "2 0\n")
	e.has(`FIND customer, COUNT(*) IN orders GROUP BY customer ORDER BY COUNT(*) DESC LIMIT 1 OFFSET 1`, "2 2\n1 record")
	e.has(`EXPLAIN ANALYZE FIND customer, COUNT(*) AS n, SUM(total) IN orders WHERE id > 0 GROUP BY customer HAVING n > 1 ORDER BY n LIMIT 1`,
		"work out COUNT(*), SUM(total) for each customer <nil> 3", "keep those having COUNT(*) > 1 <nil> 2", "sort by COUNT(*)", "keep 1")
	rs, err := e.s.Exec(`FIND customer.name, SUM(total), COUNT(DISTINCT customer.name) AS "n n" IN orders GROUP BY customer.name; FIND id AS x, customer.name IN orders`)
	if err != nil || !reflect.DeepEqual(rs[0].Columns, []string{"customer.name", "SUM(total)", "n n"}) || !reflect.DeepEqual(rs[1].Columns, []string{"x", "customer.name"}) {
		t.Fatal(rs, err)
	}
	for q, want := range map[string]string{
		`FIND id, COUNT(*) IN orders`:                                    "id has many values in a group; add it to GROUP BY, or ask for a total such as MAX(id)",
		`FIND customer IN orders GROUP BY customer ORDER BY id`:          "id has many values",
		`FIND customer IN orders HAVING customer = 1`:                    "customer has many values",
		`FIND RECORDS IN orders GROUP BY id`:                             "name the fields",
		`FIND SUM(note) IN orders`:                                       "SUM needs a number, and note is TEXT",
		`FIND SUM(nope) IN orders`:                                       "no field nope",
		`FIND COUNT(*) IN orders GROUP BY nope`:                          "no field nope",
		`FIND customer IN orders GROUP BY customer HAVING MIN(id) = "x"`: "cannot hold",
	} {
		e.fails(q, want)
	}
	e.has(`CREATE COLLECTION n WITH SCHEMA {id: INT PRIMARY KEY, f: FLOAT}; INSERT INTO n {id: 9223372036854775807, f: 1e308}, {id: 9223372036854775806, f: 1e308}, {id: -9223372036854775808}`)
	e.has(`FIND SUM(id), AVG(id) IN n`, fmt.Sprint(int64(math.MaxInt64-2)), "3.07") // although it passes the limit on the way
	e.has(`FIND AVG(id) IN n WHERE id < 0`, "-9.223372036854775808e+18"[:12])
	e.fails(`FIND SUM(id) IN n WHERE id > 0`, "SUM(id) is too large for INT")
	e.fails(`FIND SUM(f) IN n`, "SUM(f) is too large for FLOAT")
	// Missing numbers keep their place in a group of several fields.
	e.has(`CREATE COLLECTION m WITH SCHEMA {id: INT PRIMARY KEY, a: INT, b: INT}; INSERT INTO m {id: 1, a: 5}, {id: 2, b: 5}, {id: 3, b: 5}`)
	e.has(`FIND a, b, COUNT(*) IN m GROUP BY a, b`, "<nil> 5 2\n5 <nil> 1\n2 records")
	// A name lasts for one FIND.
	e.has(`FIND a AS b IN m ORDER BY b DESC LIMIT 1`, "5\n1 record")
	e.fails(`FIND id AS x IN m; FIND id IN m ORDER BY x`, "no field x")
	// Long texts that an index would cut are still different groups.
	long := strings.Repeat("x", 300)
	e.has(`CREATE COLLECTION l WITH SCHEMA {id: INT PRIMARY KEY, a: TEXT}; INSERT INTO l {id: 1, a: "` + long + `1"}, {id: 2, a: "` + long + `2"}, {id: 3, a: ""}, {id: 4}`)
	e.has(`FIND COUNT(DISTINCT a) IN l; FIND a, COUNT(*) IN l GROUP BY a`, "3\n1 record", "4 records")
}

// Totals agree with adding up the records in Go.
func TestTotalsAgainstModel(t *testing.T) {
	for seed := range int64(8) {
		r := rand.New(rand.NewSource(seed))
		e := setup(t)
		e.has(`CREATE COLLECTION g WITH SCHEMA {id: INT PRIMARY KEY, name: TEXT};
			CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, g: INT REFERENCES g, n: INT, b: BOOL}; CREATE INDEX i ON c (n)`)
		type sum struct {
			rows, n, total int64
			lo, hi         any
			kinds          map[int64]bool
		}
		names := []string{"a", "b", "a", "é"} // two share a name
		for i, n := range names {
			e.has(fmt.Sprintf(`INSERT INTO g {id: %d, name: "%s"}`, i, n))
		}
		all := map[string]*sum{}
		from := int64(r.Intn(20) - 10)
		var rows []string
		for i := range 400 {
			g, n, b := r.Intn(5), int64(r.Intn(20)-10), r.Intn(3)
			gs, ns, bs := "NULL", "NULL", []string{"TRUE", "FALSE", "NULL"}[b]
			key := "<nil>"
			if g < 4 {
				gs, key = fmt.Sprint(g), names[g]
			}
			key += " " + map[int]string{0: "true", 1: "false", 2: "<nil>"}[b]
			has := r.Intn(6) > 0
			if has {
				ns = fmt.Sprint(n)
			}
			rows = append(rows, fmt.Sprintf(`{id: %d, g: %s, n: %s, b: %s}`, i, gs, ns, bs))
			if !has || n < from {
				continue // not selected
			}
			s := all[key]
			if s == nil {
				s = &sum{lo: n, hi: n, kinds: map[int64]bool{}}
				all[key] = s
			}
			s.rows++
			s.n++
			s.total += n
			s.lo, s.hi = min(s.lo.(int64), n), max(s.hi.(int64), n)
			s.kinds[n] = true
		}
		e.has(`INSERT INTO c ` + strings.Join(rows, ","))
		var want []string
		for k, s := range all {
			if s.rows > 3 {
				want = append(want, fmt.Sprint(k, " ", s.rows, " ", s.n, " ", s.total, " ", float64(s.total)/float64(s.n), " ", s.lo, " ", s.hi, " ", len(s.kinds)))
			}
		}
		got := strings.Split(strings.TrimSpace(do(t, e.s, fmt.Sprintf(`FIND g.name, b, COUNT(*), COUNT(n), SUM(n), AVG(n), MIN(n), MAX(n), COUNT(DISTINCT n) IN c WHERE n >= %d GROUP BY g.name, b HAVING COUNT(*) > 3`, from))), "\n")
		got = got[:len(got)-1]
		sort.Strings(want)
		sort.Strings(got)
		if len(want) == 0 || !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d\ngot  %q\nwant %q", seed, got, want)
		}
	}
}

func TestExecWithParameters(t *testing.T) {
	e := setup(t)
	e.has(`CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, name: TEXT, f: FLOAT}`)
	evil := `x"}; DROP COLLECTION c; --`
	if _, err := e.s.Exec(`INSERT INTO c {id: $1, name: $2, f: $3}`, 7, evil, 2); err != nil {
		t.Fatal(err)
	}
	rs, err := e.s.Exec(`FIND id, name, f IN c WHERE name = $who`, map[string]any{"who": evil})
	if err != nil || !reflect.DeepEqual(rs[0].Rows, [][]any{{int64(7), evil, 2.0}}) {
		t.Fatal(rs, err)
	}
	if _, err := e.s.Exec(`FIND id IN c WHERE id = $1`, "7"); err == nil {
		t.Fatal("text was taken as a number")
	}
}
