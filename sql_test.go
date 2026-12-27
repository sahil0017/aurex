package aurex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os/exec"
	"strings"
	"testing"
)

const sqlShop = `
	CREATE TABLE regions (code TEXT PRIMARY KEY, name TEXT, boss INTEGER);
	CREATE TABLE customers (id INTEGER PRIMARY KEY, name TEXT NOT NULL, region TEXT REFERENCES regions(code) ON DELETE SET NULL, tier INT);
	CREATE TABLE orders (id INT, customer INT, total REAL, paid BOOLEAN, PRIMARY KEY (id), FOREIGN KEY (customer) REFERENCES customers (id) ON DELETE CASCADE);
	INSERT INTO regions (code, name, boss) VALUES ('eu', 'Europe', 2), ('us', 'America', NULL);
	INSERT INTO customers (id, name, region, tier) VALUES (1, 'Acme', 'eu', 1), (2, 'Beta', 'us', 2), (3, 'Gone', NULL, 1);
	INSERT INTO orders (id, customer, total, paid) VALUES (10, 1, 5, TRUE), (11, 2, 7, FALSE), (12, 1, 9, NULL);`

func TestJoins(t *testing.T) {
	e := setup(t)
	e.has(sqlShop)
	e.has(`FIND o.id, c.name IN orders AS o JOIN customers AS c ON c.id = o.customer`, "10 Acme\n11 Beta\n12 Acme\n3 records")
	e.has(`FIND customers.name, orders.id IN customers LEFT JOIN orders ON orders.customer = customers.id`, "Acme 10\nAcme 12\nBeta 11\nGone <nil>\n")
	e.has(`FIND c.name IN customers AS c LEFT JOIN orders AS o ON o.customer = c.id WHERE o.id IS NULL`, "Gone\n1 record")
	// A condition in ON decides a match, and one in WHERE a result.
	e.has(`FIND c.name, o.id IN customers AS c LEFT JOIN orders AS o ON o.customer = c.id AND o.total > 8`, "Acme 12\nBeta <nil>\nGone <nil>\n")
	e.has(`FIND c.name, o.id IN customers AS c LEFT JOIN orders AS o ON o.customer = c.id WHERE o.total > 8`, "Acme 12\n1 record")
	// With itself, on something other than equality, and with references followed.
	e.has(`FIND a.name, b.name IN customers AS a JOIN customers AS b ON a.id < b.id AND a.tier = b.tier`, "Acme Gone\n1 record")
	e.has(`FIND r.name, b.name, o.customer.name IN regions AS r JOIN customers AS b ON b.id = r.boss JOIN orders AS o ON o.customer.region = r.code`, "Europe Beta Acme\nEurope Beta Acme\n2 records")
	// Names that only one of them has need no prefix.
	e.has(`FIND name, total IN orders JOIN customers ON customers.id = customer WHERE paid = TRUE ORDER BY total`, "Acme 5\n1 record")
	e.has(`FIND c.name, COUNT(o.id) AS n, SUM(o.total) IN customers AS c LEFT JOIN orders AS o ON o.customer = c.id GROUP BY c.name ORDER BY n DESC, c.name DESC`, "Acme 2 14\nBeta 1 7\nGone 0 <nil>\n")
	e.has(`FIND RECORDS IN regions AS r JOIN customers AS c ON c.region = r.code WHERE r.code = "us"`, "us America <nil> 2 Beta us 2\n1 record")
	e.has(`FIND id IN customers WHERE id = tier`, "1\n2\n2 records")
	e.has(`FIND customer, COUNT(*) IN orders GROUP BY customer HAVING SUM(total) > MAX(id)`, "1 2\n1 record")

	rs, err := e.s.Exec(`FIND o.id, c.name IN orders AS o JOIN customers AS c ON c.id = o.customer; FIND RECORDS IN orders AS o JOIN customers AS c ON c.id = o.customer;
		SELECT o.id, c.name FROM orders o JOIN customers c ON c.id = o.customer; SELECT c.*, o.id FROM orders o JOIN customers c ON c.id = o.customer; SELECT c.name n, COUNT(*) FROM customers c GROUP BY n`)
	if err == nil {
		t.Fatal("GROUP BY takes fields, not the names of results", rs)
	}
	for i, want := range []string{"o.id c.name", "o.id o.customer o.total o.paid c.id c.name c.region c.tier", "id name", "c.id name region tier o.id"} {
		if got := strings.Join(rs[i].Columns, " "); got != want {
			t.Errorf("columns %q, want %q", got, want)
		}
	}
	for q, want := range map[string]string{
		`FIND id IN orders JOIN customers ON customer = customers.id`:                                          "orders and customers both have a field id",
		`FIND nope IN orders JOIN customers ON customer = customers.id`:                                        "none of the collections joined",
		`FIND a.id IN orders JOIN orders ON 1 = 1`:                                                             "expected a field",
		`FIND orders.id IN orders JOIN orders ON orders.id = orders.id`:                                        "read twice",
		`FIND o.id IN orders AS o JOIN customers AS c ON c.name = o.id`:                                        "cannot compare",
		`FIND o.id IN orders AS o JOIN customers AS c ON c.region = r.code JOIN regions AS r ON r.boss = c.id`: "joined later",
		`FIND id IN customers WHERE name = Acme`:                                                               "put it in quotes",
		`FIND id IN customers WHERE name = nope.x`:                                                             "no field nope",
		`FIND o.id IN orders AS o RIGHT JOIN customers AS c ON c.id = o.id`:                                    "expected ;",
		`RECALL * WHERE subject = attribute`:                                                                   "expected a quoted string",
		`FIND x.id IN orders AS o JOIN customers AS c ON c.id = o.id`:                                          "has the name or a field x",
	} {
		e.fails(q, want)
	}
}

func TestExplainJoins(t *testing.T) {
	e := setup(t)
	var b strings.Builder
	b.WriteString(`CREATE TABLE c (id INT PRIMARY KEY, name TEXT); CREATE TABLE o (id INT PRIMARY KEY, c INT REFERENCES c, code TEXT); CREATE TABLE k (id INT PRIMARY KEY, code TEXT); BEGIN;`)
	for i := range 200 {
		fmt.Fprintf(&b, `INSERT INTO c (id, name) VALUES (%d, 'c%d');`, i, i)
	}
	for i := range 4000 {
		fmt.Fprintf(&b, `INSERT INTO o (id, c, code) VALUES (%d, %d, 'x%d'); INSERT INTO k (id, code) VALUES (%[1]d, 'x%[1]d');`, i, i%200, i)
	}
	e.has(b.String() + "COMMIT")
	e.has(`EXPLAIN SELECT * FROM o JOIN c ON c.id = o.c WHERE o.id = 7`, "look up o by primary key", "for each, look up c by primary key: c.id = o.c")
	// Written one way round and done the other.
	e.has(`EXPLAIN SELECT * FROM o JOIN c ON c.id = o.c WHERE c.id = 7`, "look up c by primary key", "for each, look up o by index", "sort by primary keys")
	e.has(`EXPLAIN SELECT COUNT(*) FROM o JOIN c ON c.id = o.c`, "match with those c in memory by c.id = o.c", "!sort")
	e.has(`EXPLAIN SELECT o.id FROM o JOIN k ON k.code = o.code WHERE o.id = 7`, "read every record in k", "CREATE INDEX by_code ON k (code)")
	e.has(`EXPLAIN ANALYZE SELECT o.id FROM o JOIN c ON c.id = o.c LIMIT 3`, "keep 3", "for each, look up c")
	e.has(`EXPLAIN SELECT * FROM o LEFT JOIN c ON c.id = o.c WHERE c.name = 'c1'`, "!without a match")
	e.has(`EXPLAIN SELECT * FROM o LEFT JOIN c ON c.id = o.c WHERE c.name IS NULL`, "keep those without a match; then only where c.name IS NULL")
}

func TestSQL(t *testing.T) {
	e := setup(t)
	e.has(sqlShop)
	e.has(`SELECT DISTINCT customer FROM orders ORDER BY customer DESC`, "2\n1\n2 records")
	e.has(`SELECT name FROM customers WHERE name LIKE '_e%' OR name NOT LIKE '%e%'`, "Beta\n1 record")
	e.has(`SELECT id, total FROM orders WHERE total NOT BETWEEN 6 AND 8 ORDER BY 2 DESC`, "12 9\n10 5\n2 records")
	e.has(`SELECT c.name AS "who is it", COUNT(*) n FROM orders o INNER JOIN customers c ON c.id = o.customer GROUP BY c.name HAVING n > 1`, "Acme 2\n1 record")
	e.has(`START TRANSACTION; UPDATE customers SET tier = 9 WHERE id = 1; ROLLBACK; SELECT tier FROM customers WHERE id = 1`, "1\n1 record")
	e.has(`DELETE FROM customers WHERE id = 1; SELECT COUNT(*) FROM orders`, "1\n1 record")
	e.has(`CREATE TABLE IF NOT EXISTS customers (id INT PRIMARY KEY); CREATE TABLE IF NOT EXISTS u (id BIGINT PRIMARY KEY, mail VARCHAR UNIQUE, a NUMERIC(6,2), b INT, UNIQUE (a, b)); INSERT INTO u (id, mail) VALUES (1, 'x')`, "left as it is", "created collection u")
	e.fails(`INSERT INTO u (id, mail) VALUES (2, 'x')`, "must be unique")
	e.has(`ALTER TABLE u ADD COLUMN extra TEXT; ALTER TABLE u RENAME extra TO more; ALTER TABLE u DROP COLUMN more; DROP TABLE u; DROP TABLE IF EXISTS u`, "there is no collection u")
	for q, want := range map[string]string{
		`DELETE FROM orders`:                                                   "or ALL to affect every record",
		`SELECT * FROM orders, customers`:                                      "JOIN ... ON",
		`SELECT * FROM orders INTERSECT SELECT * FROM orders`:                  "not in the part of SQL",
		`SELECT * FROM orders o RIGHT JOIN customers c ON o.id = c.id`:         "not in the part of SQL",
		`SELECT DISTINCT COUNT(*) FROM orders`:                                 "DISTINCT cannot be used",
		`SELECT * FROM orders GROUP BY id`:                                     "name the fields",
		`SELECT x.* FROM orders`:                                               "nothing here is called x",
		`SELECT UPPER(name) FROM customers`:                                    "expected a field, or one of",
		`SELECT id FROM orders ORDER BY 2`:                                     "position",
		`INSERT INTO orders (id, id) VALUES (1, 2)`:                            "given twice",
		`INSERT INTO orders (id, total) VALUES (1)`:                            "expected ,",
		`CREATE TABLE z (id INT PRIMARY KEY, n VARCHAR(20))`:                   "leave them out",
		`CREATE TABLE z (id INT PRIMARY KEY, n INT DEFAULT 1)`:                 "not in the part of SQL",
		`CREATE TABLE z (id INT PRIMARY KEY, n TEXT REFERENCES regions(name))`: "reference is to the primary key",
	} {
		e.fails(q, want)
	}
}

// oracle runs statements in SQLite, which Python's standard library includes.
const oracle = `
import json, sqlite3, sys
db = sqlite3.connect(":memory:")
out = []
for q in json.load(sys.stdin):
    out.append([list(r) for r in db.execute(q)])
json.dump(out, sys.stdout)`

// Random queries give the same results, in the same order, as in SQLite, whatever
// indexes there are.
func TestSQLAgreesWithSQLite(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("needs python3")
	}
	plans, rows, queries := map[string]int{}, 0, 0
	for seed := range int64(10) {
		r := rand.New(rand.NewSource(seed))
		e := setup(t)
		pick := func(s ...string) string { return s[r.Intn(len(s))] }
		var ours, theirs []string
		both := func(q string) { ours, theirs = append(ours, q), append(theirs, q) }
		both(`CREATE TABLE r (code TEXT PRIMARY KEY, name TEXT, boss INT)`)
		both(`CREATE TABLE c (id INT PRIMARY KEY, name TEXT, region TEXT REFERENCES r, tier INT)`)
		both(`CREATE TABLE o (id INT PRIMARY KEY, customer INT REFERENCES c, total FLOAT, n INT, note TEXT)`)
		long := strings.Repeat("ab", 80)
		text := func() string { return pick(`'a'`, `'ab'`, `'b'`, `''`, `'Ba'`, `'`+long+`'`, `'`+long+`c'`, "NULL") }
		small := func() string { return pick("0", "1", "2", "3", "4", "-1", "NULL") }
		size := []int{4 + r.Intn(4), 5 + r.Intn(60), r.Intn(200)}
		if seed == 0 {
			size[2] = 0
		}
		for i := range size[0] {
			both(fmt.Sprintf(`INSERT INTO r (code, name, boss) VALUES ('r%d', %s, %s)`, i, text(), small()))
		}
		for i := range size[1] {
			region := "NULL"
			if r.Intn(5) > 0 {
				region = fmt.Sprintf("'r%d'", r.Intn(size[0]))
			}
			both(fmt.Sprintf(`INSERT INTO c (id, name, region, tier) VALUES (%d, %s, %s, %s)`, i, text(), region, small()))
		}
		for i := range size[2] {
			c := fmt.Sprint(r.Intn(size[1]))
			if r.Intn(8) == 0 {
				c = "NULL"
			}
			both(fmt.Sprintf(`INSERT INTO o (id, customer, total, n, note) VALUES (%d, %s, %s, %s, %s)`, (i*37)%211-9, c, pick("0.5", "1.5", "2", "-1", "1e3", "NULL"), small(), text()))
		}
		if seed%2 == 1 {
			ours = append(ours, `CREATE INDEX a ON o (n)`, `CREATE INDEX b ON o (note, n)`, `CREATE INDEX c ON c (tier, name)`, `CREATE INDEX d ON c (name)`, `CREATE INDEX e ON r (boss)`)
		}
		setups := len(theirs)
		var checks []string
		fields := map[string][]string{
			"r": {"INT boss", "TEXT code", "TEXT name"},
			"c": {"INT id", "INT tier", "TEXT name", "TEXT region"},
			"o": {"INT id", "INT customer", "INT n", "NUM total", "TEXT note"},
		}
		keys := map[string]string{"r": "code", "c": "id", "o": "id"}
		for range 150 {
			// The tables, called t0, t1 and so on.
			n := 1 + r.Intn(3)
			var tables []string
			for range n {
				tables = append(tables, pick("r", "c", "o"))
			}
			field := func(most int, kind string) string {
				for {
					i := r.Intn(most)
					k, name, _ := strings.Cut(pick(fields[tables[i]]...), " ")
					if kind == "" || k == kind || kind == "NUM" && k == "INT" {
						return fmt.Sprintf("t%d.%s", i, name)
					}
				}
			}
			cmp := func() string { return pick("=", "=", "<", "<=", ">", ">=", "<>") }
			// num is a number, which may be calculated. Halves and small numbers add up
			// to the same in any order, but the results of dividing do not.
			num := func(most int, divide bool) string {
				a := field(most, "NUM")
				switch r.Intn(6) {
				case 0:
					return a + pick(" + ", " - ", " * ") + field(most, "NUM")
				case 1:
					return "(" + a + pick(" + ", " - ") + pick("1", "2.5") + ") * " + field(most, "INT")
				case 2:
					return "-" + a + " * 2 - " + field(most, "INT") + " % 3"
				case 3:
					if divide {
						return a + " / " + field(most, "NUM")
					}
				}
				return a
			}
			sub := func(kind string) (from, f string) {
				t := pick("r", "c", "o")
				for k := ""; k != kind && !(kind == "NUM" && k == "INT"); {
					k, f, _ = strings.Cut(pick(fields[t]...), " ")
				}
				return " FROM " + t + " AS s WHERE s." + keys[t] + pick(" <> ", " < ", " > ") + map[bool]string{true: "'r2'", false: "7"}[t == "r"], "s." + f
			}
			var cond func(most, depth int) string
			cond = func(most, depth int) string {
				if depth > 0 && r.Intn(2) == 0 {
					return "(" + cond(most, depth-1) + pick(" AND ", " AND ", " OR ") + cond(most, depth-1) + ")"
				}
				switch r.Intn(12) {
				case 0:
					return field(most, "") + pick(" IS NULL", " IS NOT NULL")
				case 1:
					return "NOT " + cond(most, 0)
				case 2:
					return field(most, "TEXT") + pick(" LIKE ", " NOT LIKE ") + pick("'%b'", "'a%'", "'_'", "'%A%b%'", "'r%'")
				case 3:
					return field(most, "NUM") + pick(" IN ", " NOT IN ") + "(1, 2, 7)"
				case 4:
					return field(most, "TEXT") + " " + cmp() + " " + pick("'a'", "'ab'", "'r1'", "'"+long+"'")
				case 5:
					return field(most, "NUM") + " " + cmp() + " " + field(most, "NUM")
				case 6:
					return field(most, "TEXT") + " " + cmp() + " " + field(most, "TEXT")
				case 7:
					return field(most, "NUM") + pick(" BETWEEN ", " NOT BETWEEN ") + "0 AND 2"
				case 8:
					kind := pick("NUM", "TEXT")
					from, f := sub(kind)
					if r.Intn(2) == 0 {
						from += " AND " + f + " IS NOT NULL"
					}
					return field(most, kind) + pick(" IN ", " IN ", " NOT IN ") + "(SELECT " + f + from + ")"
				case 9:
					from, f := sub("NUM")
					return num(most, true) + " " + cmp() + " (SELECT " + pick("MIN", "MAX", "AVG", "SUM") + "(" + f + ")" + from + ")"
				case 10:
					return num(most, true) + " " + cmp() + " " + num(most, true)
				default:
					return num(most, true) + " " + cmp() + " " + fmt.Sprint(r.Intn(8)-1)
				}
			}
			from := " FROM " + tables[0] + " AS t0"
			for i := 1; i < n; i++ {
				from += pick(" JOIN ", " LEFT JOIN ") + tables[i] + fmt.Sprintf(" AS t%d ON ", i)
				kind := pick("INT", "TEXT")
				mine := ""
				for k := ""; k != kind; {
					k, mine, _ = strings.Cut(pick(fields[tables[i]]...), " ")
				}
				on := fmt.Sprintf("t%d.%s = %s", i, mine, field(i, kind))
				switch r.Intn(6) {
				case 0:
					on += " AND " + cond(i+1, 1)
				case 1:
					on = cond(i+1, 1)
				case 2:
					on += " AND " + field(i+1, "NUM") + " = " + pick("1", "2")
				}
				from += on
			}
			if r.Intn(3) > 0 {
				from += " WHERE " + cond(n, 2)
			}
			var q, order string
			limit := ""
			if r.Intn(4) == 0 {
				limit = " LIMIT " + pick("1", "3", "10") + pick("", " OFFSET 1", " OFFSET 4")
			}
			switch r.Intn(8) {
			case 5:
				g := num(n, true)
				total := "SUM(" + num(n, false) + ")"
				q = "SELECT " + g + " AS g, " + total + " * 2 - COUNT(*) AS x, MAX(" + num(n, true) + ")" + from + " GROUP BY " + g + " HAVING COUNT(*) + 1 > " + pick("1", "2")
				order = " ORDER BY " + g
			case 6, 7:
				a, b, c, d := num(n, true), field(n, "TEXT"), num(n, true), field(n, "TEXT")
				q = "SELECT " + a + " AS x, " + b + " AS y" + from
				q += pick(" UNION ", " UNION ALL ") + "SELECT " + c + ", " + d + from
				if r.Intn(2) == 0 {
					q += pick(" UNION ", " UNION ALL ") + "SELECT s.n, s.note FROM o AS s"
				}
				q += " ORDER BY " + pick("1, 2", "x DESC, y", "2, x DESC")
			case 0:
				g := field(n, "")
				q = "SELECT " + g + ", COUNT(*), COUNT(DISTINCT " + field(n, "TEXT") + "), SUM(" + field(n, "NUM") + "), MIN(" + field(n, "TEXT") + "), MAX(" + field(n, "NUM") + ")" + from + " GROUP BY " + g
				if r.Intn(2) == 0 {
					q += " HAVING COUNT(*) > " + pick("1", "2")
				}
				order = " ORDER BY " + g
			case 1:
				a, b := field(n, ""), field(n, "")
				q = "SELECT DISTINCT " + a + " AS x, " + b + " AS y" + from
				order = " ORDER BY " + a + ", " + b
			default:
				q = "SELECT " + field(n, "") + ", " + field(n, "") + from
				var ks, all []string
				for i, x := range tables {
					ks = append(ks, fmt.Sprintf("t%d.%s", i, keys[x]))
					all = append(all, fmt.Sprintf("t%d.%s AS k%d", i, keys[x], i))
				}
				q = strings.Replace(q, "SELECT ", "SELECT "+strings.Join(all, ", ")+", ", 1)
				by := ""
				if r.Intn(2) == 0 {
					by = " ORDER BY " + field(n, "") + pick("", " DESC") + ", " + field(n, "") + pick("", " DESC")
					q += by
					order = ", " + strings.Join(ks, ", ")
				} else {
					order = " ORDER BY " + strings.Join(ks, ", ")
				}
			}
			checks = append(checks, q+limit)
			theirs = append(theirs, q+order+limit)
		}
		in, _ := json.Marshal(theirs)
		cmd := exec.Command(python, "-c", oracle)
		var stderr bytes.Buffer
		cmd.Stdin, cmd.Stderr = bytes.NewReader(in), &stderr
		got, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v\n%s", err, &stderr)
		}
		var want [][][]any
		if err := json.Unmarshal(got, &want); err != nil {
			t.Fatal(err)
		}
		do(t, e.s, "BEGIN;"+strings.Join(ours, ";\n")+"; COMMIT")
		for i, q := range checks {
			rs, err := e.s.Exec(q)
			if err != nil {
				t.Fatalf("seed %d: %s\n%v", seed, q, err)
			}
			show := func(rows [][]any) string {
				var b strings.Builder
				for _, r := range rows {
					for _, v := range r {
						if v == 0.0 {
							v = 0.0 // or it could be negative zero, which is equal
						}
						fmt.Fprintf(&b, "%v|", v)
					}
					b.WriteByte('\n')
				}
				return b.String()
			}
			back, _ := json.Marshal(rs[0].Rows)
			var mine [][]any
			_ = json.Unmarshal(back, &mine)
			how := do(t, e.s, "EXPLAIN ANALYZE "+q)
			if a, b := show(mine), show(want[setups+i]); a != b {
				x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
				at := 0
				for at < min(len(x), len(y)) && x[at] == y[at] {
					at++
				}
				t.Fatalf("seed %d: %s\n%s\nAUREX has %d rows and SQLite %d, which differ from %d:\n%.300q\n%.300q", seed, q, how, len(x)-1, len(y)-1, at, x[at:min(at+4, len(x))], y[at:min(at+4, len(y))])
			}
			rows += len(mine)
			queries++
			for _, k := range []string{"for each, look up", "by primary key: ", "by index a", "by index b", "by index c", "by index d", "by index e", " reference\"", "in memory by", "in memory,", "sort by primary keys", "without a match", "then only where", "in parentheses", "leaving out repeats"} {
				if strings.Contains(how, k) {
					plans[k]++
				}
			}
		}
		e.has(`INSPECT DATABASE`, "intact")
	}
	t.Logf("%d queries, %d rows; plans used: %v", queries, rows, plans)
	if rows < 1000 || len(plans) < 10 {
		t.Fatal("this tested too little")
	}
}
