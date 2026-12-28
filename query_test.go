package aurex

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/query/aql"
)

// testdata/sqlite.json has queries, changes, and what SQLite answered.
func TestSameAsSQLite(t *testing.T) {
	b, err := os.ReadFile("testdata/sqlite.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Setup []string
		Steps []struct {
			SQL  string
			Rows [][]any
		}
	}
	if err := json.Unmarshal(b, &data); err != nil {
		t.Fatal(err)
	}
	e := setup(t)
	do(t, e.s, strings.Join(data.Setup, ";\n"))
	for _, st := range data.Steps {
		r, err := e.s.Exec(st.SQL)
		if err != nil {
			t.Errorf("%s\n%v", st.SQL, err)
			continue
		}
		if st.Rows == nil {
			continue
		}
		got, want := r[0].Rows, st.Rows
		if len(got) != len(want) {
			t.Errorf("%s\ngave %d rows, want %d", st.SQL, len(got), len(want))
			continue
		}
		for i := range got {
			for j := range got[i] {
				if !sameNumber(got[i][j], want[i][j]) {
					t.Errorf("%s\nrow %d: got %v, want %v", st.SQL, i, got[i], want[i])
					break
				}
			}
		}
	}
}

func sameNumber(a, b any) bool {
	number := func(v any) (float64, bool) {
		switch x := v.(type) {
		case bool:
			if x {
				return 1, true
			}
			return 0, true
		case int64:
			return float64(x), true
		case float64:
			return x, true
		case aql.Decimal:
			return x.Float(), true
		}
		return 0, false
	}
	x, ok1 := number(a)
	y, ok2 := number(b)
	if ok1 && ok2 {
		return math.Abs(x-y) < 1e-5
	}
	return a == b
}

func market(t *testing.T) *env {
	e := setup(t)
	do(t, e.s, `CREATE TABLE regions (id INT PRIMARY KEY, name TEXT);
		CREATE TABLE customers (id INT PRIMARY KEY, name TEXT NOT NULL, region INT REFERENCES regions(id), since TIMESTAMP);
		CREATE TABLE orders (id INT PRIMARY KEY, customer INT REFERENCES customers(id), total DECIMAL(10, 2), at TIMESTAMP);
		INSERT INTO regions (id, name) VALUES (1, 'north'), (2, 'south');
		INSERT INTO customers (id, name, region, since) VALUES (1, 'Acme', 1, '2025-01-31'), (2, 'Beta', 2, '2025-06-01'), (3, 'Cora', NULL, NULL);
		INSERT INTO orders (id, customer, total, at) VALUES (1, 1, 10.10, '2026-01-05'), (2, 1, 20.20, '2026-01-31T10:00:00Z'), (3, 2, 5.55, '2026-02-01')`)
	return e
}

func TestQueries(t *testing.T) {
	e := market(t)
	for q, want := range map[string]string{
		// Numbers with places stay exact, whatever they go through.
		`SELECT SUM(total * 1.1) AS s FROM orders WHERE EXISTS (SELECT 1 FROM regions)`:                                       "39.435",
		`SELECT id FROM orders WHERE total = (SELECT MAX(p.total) FROM orders p WHERE p.customer = orders.customer) AND id=2`: "2",
		`SELECT CASE WHEN id = 1 THEN total ELSE 0 END AS x FROM orders ORDER BY id`:                                          "10.10 | 0.00 | 0.00",
		`SELECT ROUND(total, 1) AS r, CEIL(total) AS c, FLOOR(-total) AS f FROM orders WHERE id = 3`:                          "5.6 6 -6",
		`SELECT CAST('12.345' AS DECIMAL(6, 2)) AS a, CAST(7.5 AS INT) AS b, CAST(12 AS TEXT) || '!' AS c`:                    "12.35 8 12!",
		// References can be followed, and names are looked up in the query around.
		`SELECT name, UPPER(region.name) AS r FROM customers ORDER BY id`:                                                                 "Acme NORTH | Beta SOUTH | Cora <nil>",
		`SELECT region.name AS r, COUNT(*) FILTER (WHERE id > 1) AS n FROM customers GROUP BY region.name ORDER BY r`:                     "<nil> 1 | north 0 | south 1",
		`SELECT name FROM customers WHERE EXISTS (SELECT 1 FROM orders WHERE customer = customers.id AND at < since + INTERVAL '1 year')`: "Acme | Beta",
		// Times.
		`SELECT DATE_TRUNC('month', at) AS m, SUM(total) AS s FROM orders GROUP BY m ORDER BY m`:                "2026-01-01T00:00:00.000000000Z 30.30 | 2026-02-01T00:00:00.000000000Z 5.55",
		`SELECT EXTRACT(YEAR FROM at) AS y, EXTRACT(DOW FROM at) AS d, DATE(at) AS x FROM orders WHERE id = 2`:  "2026 6 2026-01-31",
		`SELECT id FROM orders WHERE LOWER('X') = 'x' AND at BETWEEN '2026-01-10' AND '2026-02-01' ORDER BY id`: "2 | 3",
		`SELECT id FROM orders WHERE at > NOW() - INTERVAL '150 days' ORDER BY id DESC LIMIT 1`:                 "3",
		`WITH d(x) AS (SELECT '2026-01-10') SELECT id FROM orders, d WHERE at > d.x ORDER BY id`:                "2 | 3",
		// Text over many records, windows over totals, and names used in ORDER BY.
		`SELECT STRING_AGG(name, ', ') AS s FROM customers`:                                                                      "Acme, Beta, Cora",
		`SELECT customer, SUM(total) AS s, RANK() OVER (ORDER BY SUM(total) DESC) AS r FROM orders GROUP BY customer ORDER BY r`: "1 30.30 1 | 2 5.55 2",
		`SELECT id FROM orders ORDER BY total * -1 LIMIT 1`:                                                                      "2",
		`SELECT id, since FROM customers ORDER BY since DESC NULLS FIRST LIMIT 1`:                                                "3 <nil>",
		`SELECT name FROM customers NATURAL`:                                                                                     "",
		// AQL's own way of writing them.
		`FIND name, CASE WHEN region IS NULL THEN 'none' ELSE region.name END AS r IN customers`: "Acme north | Beta south | Cora none",
		`FIND id IN customers WHERE LENGTH(name) = 4 AND name STARTS WITH 'b'`:                   "2",
	} {
		r, err := e.s.Exec(q)
		if want == "" {
			if err == nil {
				t.Errorf("%s\nworked", q)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s\n%v", q, err)
			continue
		}
		var rows []string
		for _, row := range r[0].Rows {
			var cells []string
			for _, v := range row {
				cells = append(cells, fmt.Sprint(v))
			}
			rows = append(rows, strings.Join(cells, " "))
		}
		if got := strings.Join(rows, " | "); got != want {
			t.Errorf("%s\ngot  %s\nwant %s", q, got, want)
		}
	}
	for q, want := range map[string]string{
		`SELECT CASE WHEN id = 1 THEN name ELSE 2 END AS x FROM customers`:                       "different types",
		`SELECT id FROM customers WHERE COALESCE(name, 'x')`:                                     "where a condition is needed",
		`SELECT name, SUM(id) OVER (ORDER BY id) AS s, COUNT(*) FROM customers`:                  "must be in GROUP BY",
		`SELECT id FROM customers WHERE RANK() OVER (ORDER BY id) = 1`:                           "only be used in the results",
		`SELECT id FROM customers WHERE LOWER(name) = 'a' AND COUNT(*) > 1`:                      "goes after GROUP BY, in HAVING",
		`SELECT id FROM customers c WHERE EXISTS (SELECT 1 FROM orders WHERE customer = c.nope)`: "no field nope",
		`SELECT UPPER(id) AS x FROM customers`:                                                   "needs text",
		`SELECT id FROM customers WHERE LOWER(name) = 3`:                                         "cannot compare",
		`SELECT (SELECT id FROM customers) AS x`:                                                 "one is needed",
		`WITH RECURSIVE t(n) AS (SELECT 1 UNION SELECT n + 1.5 FROM t) SELECT * FROM t`:          "use CAST",
		`SELECT a.id FROM orders a FULL JOIN customers b ON b.id = z.id JOIN regions z ON TRUE`:  "joined later",
		`SELECT id FROM (SELECT id FROM customers)`:                                              "expected a name",
		`WITH x AS (SELECT 1 AS a), x AS (SELECT 2 AS a) SELECT * FROM x`:                        "are called x",
		`SELECT CAST('x' AS INT) AS n`:                                                           "cannot make",
		`SELECT id FROM customers ORDER BY 7, LOWER(name)`:                                       "position",
	} {
		e.fails(q, want)
	}
}

func TestViews(t *testing.T) {
	e := market(t)
	do(t, e.s, `CREATE VIEW spent AS SELECT c.id, c.name, COALESCE(SUM(o.total), 0) AS total FROM customers c LEFT JOIN orders o ON o.customer = c.id GROUP BY c.id, c.name;
		CREATE VIEW best AS SELECT name FROM spent WHERE total > 6`)
	e.has(`SELECT * FROM spent ORDER BY id`, "Acme 30.30", "Cora 0.00")
	e.has(`FIND RECORDS IN best`, "Acme")
	e.has(`INSERT INTO orders (id, customer, total) VALUES (9, 3, 99); SELECT id FROM customers WHERE name IN (SELECT name FROM best) ORDER BY id`, "1\n3")
	e.has(`INSPECT VIEWS`, "best", "SELECT name FROM spent")
	e.fails(`CREATE VIEW best AS SELECT 1 AS one`, "already exists")
	e.fails(`CREATE VIEW orders AS SELECT 1 AS one`, "is a collection")
	e.fails(`CREATE TABLE best (id INT PRIMARY KEY)`, "is a view")
	e.fails(`CREATE VIEW bad AS SELECT id, id FROM orders`, "two results are called id")
	e.fails(`CREATE OR REPLACE VIEW spent AS SELECT * FROM best`, "reads itself")
	e.fails(`INSERT INTO best (name) VALUES ('x')`, "does not exist")
	if _, err := e.s.Exec(`CREATE VIEW p AS SELECT id FROM orders WHERE id = $1`, 1); err == nil {
		t.Error("a view kept a parameter")
	}
	e.has(`DROP VIEW best; DROP VIEW IF EXISTS best`, "dropped view", "there is no view")
	if f, _ := e.db.eng.Format(); f != 4 {
		t.Error("an earlier AUREX would not see the views")
	}
}

func TestDefaultsAndChecks(t *testing.T) {
	e := setup(t)
	do(t, e.s, `CREATE TABLE stock (id INT PRIMARY KEY, n INT NOT NULL DEFAULT 0 CHECK (n >= 0), price DECIMAL(8, 2) DEFAULT 1.5, at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, low INT, CHECK (low IS NULL OR low < n + 100))`)
	e.has(`INSERT INTO stock (id) VALUES (1); SELECT n, price, at FROM stock`, "0 1.50 2026-06-01T")
	e.has(`INSERT INTO stock (id, price) VALUES (2, NULL); SELECT id FROM stock WHERE price IS NULL`, "2")
	e.fails(`UPDATE stock SET n = n - 1 WHERE id = 1`, "stock(1) fails CHECK (n >= 0)")
	e.fails(`INSERT INTO stock (id, low) VALUES (3, 100)`, "fails CHECK")
	e.fails(`UPDATE stock SET n = CASE WHEN id = 1 THEN -5 ELSE n END ALL`, "fails CHECK")
	e.has(`BRANCH b; UPDATE stock SET n = 7 WHERE id = 1; USE BRANCH main; UPDATE stock SET low = 104 WHERE id = 2 AND n > 5`, "updated 0")
	e.fails(`ALTER TABLE stock DROP COLUMN low`, "branch b has its own version")
	do(t, e.s, `DISCARD BRANCH b`)
	e.fails(`ALTER TABLE stock DROP COLUMN low`, "uses low")
	e.fails(`ALTER TABLE stock RENAME COLUMN n TO m`, "uses n")
	e.has(`ALTER TABLE stock ADD COLUMN kind TEXT DEFAULT 'box'; SELECT kind FROM stock WHERE id = 1`, "box")
	e.fails(`CREATE TABLE x (id INT PRIMARY KEY, a INT CHECK (b > 1))`, "no field b")
	e.fails(`CREATE TABLE x (id INT PRIMARY KEY, a INT CHECK (a))`, "is not a condition")
	e.fails(`CREATE TABLE x (id INT PRIMARY KEY, a INT CHECK (a IN (SELECT 1)))`, "queries cannot be used")
	e.has(`CREATE COLLECTION y WITH SCHEMA { id: INT PRIMARY KEY, a: INT DEFAULT 3, CHECK (a > 2) }; INSERT INTO y { id: 1 }; FIND RECORDS IN y`, "1 3")
	e.fails(`INSERT INTO y { id: 2, a: 1 }`, "fails CHECK (a > 2)")
}

// One query can read records, claims, relations and tasks.
func TestQueryAcrossKinds(t *testing.T) {
	e := market(t)
	do(t, e.s, `REMEMBER Acme.growth = 0.4 AS OBSERVATION CONFIDENCE 0.9 SOURCE "crm"; REMEMBER Beta.growth = 0.1 CONFIDENCE 0.3; REMEMBER Acme.city = "Oslo";
		CONNECT Beta TO Acme AS supplies; CONNECT Cora TO Beta AS supplies; ASSIGN TASK "call Acme" TO ANYONE PRIORITY 4`)
	e.has(`SELECT c.name, k.value, SUM(o.total) AS spent FROM customers c JOIN knowledge k ON k.subject = c.name AND k.attribute = 'growth' JOIN orders o ON o.customer = c.id
		WHERE k.confidence > 0.5 GROUP BY c.name, k.value`, "Acme 0.4 30.30")
	e.has(`SELECT c.name, k.id FROM (RECALL Acme WHERE confidence > 0.5 LIMIT 5) k JOIN customers c ON c.name = k.subject ORDER BY k.id`, "Acme k1")
	e.has(`SELECT t.depth, c.id FROM (TRACE FROM Cora DEPTH 3) t JOIN customers c ON c.name = t.entity WHERE t.depth > 0 ORDER BY 1`, "1 2\n2 1")
	e.has(`SELECT source FROM relations WHERE target = 'Acme'`, "Beta")
	e.has(`SELECT title FROM tasks WHERE priority > 3 AND agent IS NULL`, "call Acme")
	e.has(`SELECT t.title, e.event FROM tasks t JOIN events e USING (task)`, "assigned to anyone")
	do(t, e.s, `CREATE TABLE tasks (id INT PRIMARY KEY); INSERT INTO tasks (id) VALUES (77)`)
	e.has(`SELECT id FROM tasks`, "77") // what the user made comes first

	do(t, e.s, `REGISTER AGENT bot; REVOKE ALL FROM bot; GRANT READ ON customers TO bot; CREATE VIEW all_orders AS SELECT * FROM orders`)
	bot := e.session("bot", true)
	contains(t, "", do(t, bot, `SELECT UPPER(name) AS n FROM customers`), []string{"ACME"})
	for _, q := range []string{`SELECT * FROM knowledge`, `SELECT * FROM (RECALL *) k`, `SELECT * FROM relations`, `SELECT * FROM all_orders`, `SELECT id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer = c.id)`,
		`SELECT UPPER(region.name) AS r FROM customers`, `UPDATE customers SET name = UPPER(name) ALL`, `DELETE FROM customers WHERE LOWER(name) = 'x'`, `INSERT INTO customers (id, name) SELECT id, 'x' FROM orders`} {
		fails(t, bot, q, "no permission to")
	}
}

func TestQueryWrites(t *testing.T) {
	e := market(t)
	e.has(`UPDATE customers SET name = UPPER(name) WHERE LENGTH(name) = 4 AND id < 3; SELECT name FROM customers ORDER BY id`, "ACME", "BETA", "Cora")
	do(t, e.s, `REMEMBER x.y = 1 AS INFERENCE DERIVED FROM customers(1)`)
	e.has(`UPDATE customers SET name = LOWER(name) WHERE id = 1 OR LOWER(name) = 'zed'`, "now stale: k1")
	e.has(`INSERT INTO orders (id, customer, total) SELECT id + 10, customer, total / 3 FROM orders; SELECT total FROM orders WHERE id = 11`, "3.37")
	e.fails(`INSERT INTO orders (id, customer) SELECT id FROM orders`, "2 fields are named")
	e.fails(`UPDATE customers SET id = ABS(id) ALL`, "primary key")
	e.fails(`UPDATE customers SET region = LENGTH(name) WHERE id = 1`, "does not exist")
	e.has(`BEGIN CONCURRENT; DELETE FROM orders WHERE EXISTS (SELECT 1 FROM customers c WHERE c.id = orders.customer AND c.name = 'BETA'); COMMIT`, "removed 2", "committed")
	e.has(`EXPLAIN SELECT c.name FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer = c.id)`, "read customers")
	e.has(`EXPLAIN ANALYZE SELECT UPPER(c.name) AS n, o.id FROM customers c JOIN orders o ON o.customer = c.id`, "join them by a hash table")
	e.has(`EXPLAIN DELETE FROM orders WHERE LOWER('A') = 'a'`, "read orders")
}

// Long queries stop when asked to, and a runaway one ends by itself.
func TestQueryLimits(t *testing.T) {
	db, err := Open("/db", Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, _ := db.Session("user", false)
	do(t, s, `REGISTER AGENT bot; LIMIT AGENT bot TO 1 SECONDS`)
	bot, _ := db.Session("bot", true)
	fails(t, bot, `WITH RECURSIVE t(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM t) SELECT COUNT(*) AS n FROM t`, "")
	fails(t, s, `WITH RECURSIVE t(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM t WHERE n < 3000) SELECT COUNT(*) AS n FROM t a, t b, t c`, "more than 5000000 rows")
	fails(t, bot, `WITH RECURSIVE t(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM t WHERE n < 30000) SELECT COUNT(*) AS n FROM t a JOIN t b ON a.n + b.n < 0`, "second")
}

// The indexes that what ran would have used, those that save the most first.
func TestIndexAdvice(t *testing.T) {
	e := market(t)
	e.has(`INSPECT ADVICE`, "no index is missed")
	do(t, e.s, `CREATE TABLE big (id INT PRIMARY KEY, owner INT, kind TEXT, n INT);
		INSERT INTO big (id, owner, kind, n) WITH RECURSIVE t(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM t WHERE i < 1000) SELECT i, MOD(i, 100), 'k' || MOD(i, 50), i FROM t`)
	do(t, e.s, `SELECT id FROM big WHERE kind = 'k7'; SELECT id FROM big WHERE kind = 'k8'; SELECT id FROM big WHERE owner = 3; SELECT id FROM big WHERE owner = 3 AND n > 900;
		SELECT id FROM big WHERE n > 5; SELECT id FROM big WHERE id = 5; SELECT id FROM customers WHERE name = 'Acme'`)
	e.has(`INSPECT ADVICE`, `CREATE INDEX by_owner_n ON big (owner, n) 2 2000 11
CREATE INDEX by_kind ON big (kind) 2 2000 40`)
	do(t, e.s, `CREATE INDEX by_owner_n ON big (owner, n); SELECT id FROM big WHERE owner = 3; UPDATE big SET n = 0 WHERE kind = 'k9'`)
	e.has(`INSPECT ADVICE`, `CREATE INDEX by_kind ON big (kind) 3 3000 60`)
	do(t, e.s, `CREATE INDEX by_kind ON big (kind)`)
	e.has(`INSPECT ADVICE`, "no index is missed")

	do(t, e.s, `DROP INDEX by_owner_n ON big; SELECT b.id FROM customers c JOIN big b ON b.owner = c.id WHERE c.id = 1`)
	e.has(`INSPECT ADVICE`, `CREATE INDEX by_owner_n ON big (owner, n) 3 3000 21`) // wanted earlier too
	do(t, e.s, `SELECT UPPER(c.name) AS n, b.id FROM customers c LEFT JOIN big b ON b.owner = c.id`)
	e.has(`INSPECT ADVICE`, `CREATE INDEX by_owner_n ON big (owner, n) 4 4000 51`)
	do(t, e.s, `CREATE INDEX by_owner ON big (owner); DROP INDEX by_kind ON big`)
	e.has(`EXPLAIN ANALYZE SELECT UPPER(kind) AS k FROM big WHERE kind = 'k1'`, "an index may help: CREATE INDEX by_kind ON big (kind)")
	do(t, e.s, `DROP TABLE big; REGISTER AGENT bot; REVOKE ALL FROM bot; GRANT READ ON customers TO bot`)
	e.has(`INSPECT ADVICE`, "no index is missed")
	fails(t, e.session("bot", true), `INSPECT ADVICE`, "no permission to INSPECT ADVICE")
}
