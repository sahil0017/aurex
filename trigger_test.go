package aurex

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

func TestKeysOfSeveralFields(t *testing.T) {
	e := setup(t)
	do(t, e.s, `CREATE TABLE lines (sale INT, item TEXT, n INT, note TEXT, PRIMARY KEY (sale, item));
		INSERT INTO lines (sale, item, n) VALUES (2, 'b', 1), (1, 'pen', 5), (2, 'a', 2), (1, 'ink', 7), (10, 'a', 9), (-1, 'z', 0)`)
	e.has(`SELECT sale, item FROM lines`, "-1 z\n1 ink\n1 pen\n2 a\n2 b\n10 a")
	e.fails(`INSERT INTO lines (sale, item) VALUES (1, 'pen')`, `a record with sale = 1 and item = "pen" already exists`)
	e.fails(`INSERT INTO lines (sale) VALUES (1)`, "item needs a value")
	e.fails(`UPDATE lines SET item = 'x' WHERE sale = 1`, "primary key")
	e.fails(`ALTER TABLE lines DROP COLUMN item`, "primary key")
	e.fails(`CREATE TABLE r (id INT PRIMARY KEY, l INT REFERENCES lines)`, "whose primary key has several fields")
	e.fails(`CREATE TABLE r (a INT PRIMARY KEY, b INT PRIMARY KEY)`, "one primary key")
	e.fails(`CREATE TABLE r (a INT, PRIMARY KEY (a, c))`, "c is not defined before this")
	e.fails(`CREATE TABLE r (a INT, b FLOAT, PRIMARY KEY (a, b))`, "cannot be the primary key")
	e.has(`INSPECT COLLECTIONS`, "sale: INT, item: TEXT, n: INT, note: TEXT, PRIMARY KEY (sale, item)")
	e.has(`UPDATE lines SET n = 6 WHERE sale = 1 AND item = 'pen'; SELECT n FROM lines WHERE item = 'pen' AND sale = 1`, "updated 1", "6")
	e.has(`UPDATE lines SET note = UPPER(item) WHERE LENGTH(item) = 3; SELECT note FROM lines WHERE sale = 1`, "INK\nPEN")
	e.has(`EXPLAIN SELECT n FROM lines WHERE item = 'pen' AND sale = 1`, "by primary key")
	e.has(`EXPLAIN SELECT n FROM lines WHERE sale = 1`, "by the start of its primary key: sale = 1", "keeping those where sale = 1 2")
	e.has(`EXPLAIN SELECT n FROM lines WHERE sale > 1 AND item = 'a'`, "by the start of its primary key: sale > 1")
	e.has(`SELECT item FROM lines WHERE sale = 1 AND item > 'inz'`, "pen")

	do(t, e.s, `REMEMBER sale.big = TRUE DERIVED FROM lines(1, "pen")`)
	e.has(`WHY k1`, `lines(1, "pen")`)
	e.has(`IMPACT lines(1, "pen")`, "k1")
	e.fails(`REMEMBER a.b = 1 DERIVED FROM lines(1)`, "has 2 fields")
	e.fails(`REMEMBER a.b = 1 DERIVED FROM lines(1, "no")`, "no such record")
	e.has(`UPDATE lines SET n = 60 WHERE sale = 1 AND item = 'pen'`, "now stale: k1")

	do(t, e.s, `CREATE TABLE sales (id INT PRIMARY KEY, who TEXT); INSERT INTO sales (id, who) VALUES (1, 'Ann'), (2, 'Bob'), (3, 'Cy')`)
	e.has(`SELECT s.who, l.item FROM sales s JOIN lines l ON l.sale = s.id`, "Ann ink\nAnn pen\nBob a\nBob b")
	e.has(`SELECT s.who, l.item FROM sales s LEFT JOIN lines l ON l.sale = s.id AND l.item = 'a'`, "Bob a")
	e.has(`ALTER TABLE lines RENAME sale TO of; SELECT item FROM lines WHERE of = 1 AND item = 'ink'`, "ink")
	e.has(`BRANCH b; UPDATE lines SET n = 1 WHERE of = 2 AND item = 'a'; DELETE FROM lines WHERE of = 10; USE BRANCH main; MERGE b; SELECT of, item, n FROM lines WHERE of > 1`, "2 a 1\n2 b 1")
	e.has(`CREATE COLLECTION pair WITH SCHEMA { a: UUID, b: TIMESTAMP, c: INT, PRIMARY KEY (b, a) }; INSERT INTO pair { a: "6BA7B810-9DAD-11D1-80B4-00C04FD430C8", b: "2026-01-02", c: 1 };
		REMEMBER p.q = 1 DERIVED FROM pair("2026-01-02", "6BA7B810-9dad-11d1-80b4-00c04fd430c8"); IMPACT pair("2026-01-02", "6ba7b810-9dad-11d1-80b4-00c04fd430c8")`, "p.q")
	e.has(`INSPECT DATABASE`, "intact")
	if f, _ := e.db.eng.Format(); f != 4 {
		t.Error("an earlier AUREX would misread the keys")
	}
}

// Queries on a key of several fields give what they do without it.
func TestKeysOfSeveralFieldsAgree(t *testing.T) {
	for seed := range int64(6) {
		keysAgree(t, rand.New(rand.NewSource(seed)))
	}
}

func keysAgree(t *testing.T, r *rand.Rand) {
	e := setup(t)
	do(t, e.s, `CREATE TABLE a (x INT, y TEXT, z INT, v INT, PRIMARY KEY (x, y, z)); CREATE TABLE b (id INT PRIMARY KEY, x INT, y TEXT, z INT, v INT);
		CREATE TABLE o (id INT PRIMARY KEY, x INT, y TEXT)`)
	seen, id := map[string]bool{}, 0
	for range 600 {
		x, y, z := r.Intn(8)-3, strings.Repeat("a", r.Intn(3))+string(rune('a'+r.Intn(3))), []int{0, 1, 111, 112, 300, -200}[r.Intn(6)]
		if k := fmt.Sprint(x, y, z); !seen[k] {
			seen[k], id = true, id+1
			do(t, e.s, fmt.Sprintf(`INSERT INTO a (x, y, z, v) VALUES (%d, '%s', %d, %d); INSERT INTO b (id, x, y, z, v) VALUES (%[4]d, %[1]d, '%[2]s', %[3]d, %[4]d)`, x, y, z, id))
		}
	}
	for i := range 12 {
		do(t, e.s, fmt.Sprintf(`INSERT INTO o (id, x, y) VALUES (%d, %d, '%c')`, i, r.Intn(9)-4, 'a'+r.Intn(3)))
	}
	ops := []string{"=", "=", "=", "<", "<=", ">", ">="}
	for i := range 400 {
		var cs []string
		if r.Intn(5) > 0 {
			cs = append(cs, fmt.Sprintf("@.x %s %d", ops[r.Intn(len(ops))], r.Intn(9)-4))
		}
		if r.Intn(3) > 0 {
			cs = append(cs, fmt.Sprintf("@.y %s '%s'", ops[r.Intn(len(ops))], strings.Repeat("a", 1+r.Intn(3))))
		}
		if r.Intn(2) > 0 || cs == nil {
			cs = append(cs, fmt.Sprintf("@.z %s %d", ops[r.Intn(len(ops))], r.Intn(400)-200))
		}
		q := `SELECT @.x, @.y, @.z, @.v FROM @ WHERE ` + strings.Join(cs, " AND ") + ` ORDER BY @.x, @.y, @.z`
		if i%3 == 0 {
			q = `SELECT o.id, @.v FROM o ` + []string{"", "LEFT "}[r.Intn(2)] + `JOIN @ ON @.x = o.x AND ` + []string{"@.y = o.y AND ", ""}[r.Intn(2)] + strings.Join(cs, " AND ") + ` ORDER BY o.id, @.v`
		}
		one, two := do(t, e.s, strings.ReplaceAll(q, "@", "a")), do(t, e.s, strings.ReplaceAll(q, "@", "b"))
		if one != two {
			t.Fatalf("%s\n%s\nwant\n%s", q, one, two)
		}
	}
}

// The name of a table can stand before its fields, in all kinds of statements.
func TestOwnName(t *testing.T) {
	e := setup(t)
	do(t, e.s, `CREATE TABLE a (id INT PRIMARY KEY, y TEXT, n INT); INSERT INTO a (id, y, n) VALUES (1, 'q', 5), (2, 'r', 6); CREATE TABLE b (id INT PRIMARY KEY, b INT REFERENCES a); INSERT INTO b (id, b) VALUES (1, 2)`)
	e.has(`SELECT a.id FROM a WHERE a.y = 'q' AND a.n + 1 = 6 ORDER BY a.id`, "1\n1 record")
	e.has(`SELECT a.y, SUM(a.n) AS n FROM a GROUP BY a.y HAVING SUM(a.n) > 5`, "r 6")
	e.has(`UPDATE a SET n = a.n * 2 WHERE a.id = 1; SELECT a.* FROM a WHERE a.id = 1`, "1 q 10")
	e.has(`EXPLAIN DELETE FROM a WHERE a.id = 1`, "primary key")
	e.has(`SELECT b.y FROM b`, "r") // the field, since it has one called that
	e.has(`DELETE FROM b WHERE id = 1; DELETE FROM a WHERE a.n = 10`, "removed 1")
	e.fails(`SELECT c.id FROM a`, "no field c")
}

func TestTriggers(t *testing.T) {
	e := setup(t)
	do(t, e.s, `CREATE TABLE stock (item TEXT PRIMARY KEY, n INT NOT NULL, changed INT);
		CREATE TABLE sales (id INT PRIMARY KEY, item TEXT REFERENCES stock ON DELETE CASCADE, n INT, note TEXT);
		CREATE TABLE log (id INT PRIMARY KEY, what TEXT);
		INSERT INTO stock (item, n) VALUES ('pen', 10), ('ink', 1);
		CREATE TRIGGER tidy BEFORE INSERT OR UPDATE ON sales FOR EACH ROW BEGIN SET NEW.note = UPPER(TRIM(NEW.note)); SELECT RAISE(ABORT, 'not enough ' || NEW.item) FROM stock WHERE item = NEW.item AND n < NEW.n; END;
		CREATE TRIGGER sell AFTER INSERT ON sales WHEN (NEW.n > 0) BEGIN UPDATE stock SET n = n - NEW.n WHERE item = NEW.item; END;
		CREATE TRIGGER gone AFTER DELETE ON sales BEGIN INSERT INTO log (id, what) SELECT COALESCE(MAX(id), 0) + 1, 'removed ' || OLD.id FROM log; END;
		CREATE TRIGGER count AFTER UPDATE OF n ON stock BEGIN UPDATE stock SET changed = COALESCE(changed, 0) + CASE WHEN NEW.n < OLD.n THEN 1 ELSE 100 END WHERE item = NEW.item; END`)
	e.has(`INSERT INTO sales (id, item, n, note) VALUES (1, 'pen', 3, ' ok '), (2, 'pen', 4, NULL), (3, 'ink', 0, 'x'); SELECT note FROM sales; SELECT * FROM stock`, "inserted 3", "OK", "ink 1", "pen 3 2")
	e.fails(`INSERT INTO sales (id, item, n) VALUES (4, 'pen', 3), (5, 'pen', 30)`, "trigger tidy: not enough pen")
	e.has(`SELECT * FROM stock`, "pen 3 2") // all of the statement is undone
	e.has(`DELETE FROM stock WHERE item = 'pen'; SELECT * FROM log`, "also removed 2", "1 removed 1\n2 removed 2")
	e.has(`INSPECT TRIGGERS`, "AFTER UPDATE OF n ON stock BEGIN UPDATE stock", "WHEN (NEW.n > 0)")

	e.fails(`CREATE TRIGGER sell AFTER INSERT ON sales BEGIN DELETE FROM log ALL; END`, "already exists")
	e.fails(`CREATE TRIGGER x AFTER INSERT ON sales BEGIN UPDATE nope SET a = 1 ALL; END`, "nope does not exist")
	e.fails(`CREATE TRIGGER x AFTER INSERT ON sales BEGIN UPDATE stock SET n = NEW.nope ALL; END`, "no field nope")
	e.fails(`CREATE TRIGGER x AFTER INSERT ON sales BEGIN UPDATE stock SET n = OLD.n ALL; END`, "no OLD")
	e.fails(`CREATE TRIGGER x AFTER DELETE ON sales WHEN (NEW.n > 1) BEGIN DELETE FROM log ALL; END`, "no NEW")
	e.fails(`CREATE TRIGGER x BEFORE INSERT ON sales BEGIN DELETE FROM log ALL; END`, "BEFORE can only use")
	e.fails(`CREATE TRIGGER x AFTER INSERT ON sales BEGIN CREATE TABLE a (id INT PRIMARY KEY); END`, "can only use INSERT")
	e.fails(`CREATE TRIGGER x BEFORE UPDATE ON sales BEGIN SET NEW.id = 3; END`, "primary key")
	e.fails(`CREATE TRIGGER x AFTER INSERT ON sales WHEN (NEW.n) BEGIN DELETE FROM log ALL; END`, "is not a condition")
	e.fails(`SELECT RAISE(ABORT, 'x')`, "only be used in a trigger")
	e.fails(`ALTER TABLE sales DROP COLUMN note`, "trigger tidy on sales would no longer work")
	e.fails(`ALTER TABLE stock RENAME n TO m`, "would no longer work")
	e.fails(`DROP TABLE log`, "trigger gone on sales would no longer work")
	if _, err := e.s.Exec(`CREATE TRIGGER p AFTER INSERT ON sales BEGIN DELETE FROM log WHERE id = $1; END`, 1); err == nil {
		t.Error("a trigger kept a parameter")
	}
	e.has(`CREATE OR REPLACE TRIGGER sell AFTER INSERT ON sales BEGIN DELETE FROM stock WHERE n > 100; END; INSERT INTO sales (id, item, n) VALUES (9, 'ink', 1); SELECT COUNT(*) AS n FROM log`, "2\n")
	e.has(`DROP TRIGGER gone; DROP TRIGGER IF EXISTS gone; DROP TABLE log`, "dropped trigger gone", "there is no trigger", "dropped collection log")
}

func TestTriggersMeetTheRest(t *testing.T) {
	e := setup(t)
	do(t, e.s, `CREATE TABLE a (id INT PRIMARY KEY, n FLOAT, at TIMESTAMP); CREATE TABLE log (id INT, k INT, PRIMARY KEY (id, k)); CREATE TABLE total (id INT PRIMARY KEY, n INT); INSERT INTO total (id, n) VALUES (1, 0);
		CREATE TRIGGER l AFTER INSERT OR UPDATE ON a BEGIN INSERT INTO log (id, k) SELECT NEW.id, COUNT(*) FROM log WHERE id = NEW.id; UPDATE total SET n = n + 1 WHERE id = 1; END;
		REMEMBER total.now = 1 DERIVED FROM total(1)`)
	e.has(`INSERT INTO a (id) VALUES (1)`, "now stale: k1")
	// What an agent may not do itself, a trigger made for it may.
	do(t, e.s, `REGISTER AGENT bot; REVOKE ALL FROM bot; GRANT READ, WRITE ON a TO bot`)
	bot := e.session("bot", true)
	do(t, bot, `INSERT INTO a (id, n, at) VALUES (2, 1.5, '2026-01-01'); UPDATE a SET n = 3 WHERE id = 2`)
	fails(t, bot, `SELECT * FROM log`, "no permission")
	fails(t, bot, `CREATE TRIGGER x AFTER INSERT ON a BEGIN DELETE FROM log ALL; END`, "may only")
	contains(t, "", do(t, bot, `INSPECT TRIGGERS`), []string{"AFTER INSERT OR UPDATE ON a"})
	e.has(`SELECT * FROM log`, "1 0\n2 0\n2 1")
	// A branch keeps what its triggers did, and merging runs none again.
	e.has(`BRANCH b; INSERT INTO a (id) VALUES (3); USE BRANCH main; SELECT n FROM total`, "3\n")
	e.has(`MERGE b; SELECT n FROM total; SELECT COUNT(*) AS n FROM log`, "4\n", "4\n")
	e.has(`BEGIN CONCURRENT; INSERT INTO a (id) VALUES (4); COMMIT; SELECT n FROM total`, "committed", "5\n")

	do(t, e.s, `CREATE TRIGGER forever AFTER UPDATE ON total BEGIN UPDATE total SET n = n + 1 WHERE id = NEW.id; END`)
	e.fails(`UPDATE total SET n = 0 WHERE id = 1`, "set each other off 32 times")
	e.has(`CREATE OR REPLACE TRIGGER forever AFTER UPDATE ON total WHEN (NEW.n < 20) BEGIN UPDATE total SET n = n + 1 WHERE id = NEW.id; END; UPDATE total SET n = 5 WHERE id = 1; SELECT n FROM total`, "20\n")
	e.has(`INSPECT DATABASE`, "intact")
	_ = e.db.eng.View(func(tx *engine.Tx) error {
		if on, err := record.Later(tx); !on || err != nil {
			t.Error("an earlier AUREX would ignore the triggers")
		}
		return nil
	})
	for text, want := range map[string]bool{
		"CREATE TRIGGER a AFTER INSERT ON t BEGIN DELETE FROM t ALL;":                                            true,
		"CREATE TRIGGER a AFTER INSERT ON t BEGIN DELETE FROM t ALL; END;":                                       false,
		"SELECT 1; CREATE OR REPLACE TRIGGER a AFTER INSERT ON t BEGIN SELECT CASE WHEN a THEN b END; SELECT 1;": true,
		"BEGIN; CREATE TABLE t (id INT);":                                                                        false,
	} {
		if aql.Unfinished(text) != want {
			t.Errorf("%s: want %v", text, want)
		}
	}
}
