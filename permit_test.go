package aurex

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/core/engine"
)

func TestPermissions(t *testing.T) {
	e := setup(t)
	e.has(`CREATE COLLECTION regions WITH SCHEMA { id: INT PRIMARY KEY, name: TEXT };
		CREATE COLLECTION customers WITH SCHEMA { id: INT PRIMARY KEY, name: TEXT, region: INT REFERENCES regions };
		CREATE COLLECTION orders WITH SCHEMA { id: INT PRIMARY KEY, customer: INT REFERENCES customers, total: INT };
		CREATE COLLECTION secrets WITH SCHEMA { id: INT PRIMARY KEY, word: TEXT };
		INSERT INTO regions { id: 1, name: "North" }; INSERT INTO customers { id: 1, name: "Acme", region: 1 };
		INSERT INTO orders { id: 1, customer: 1, total: 5 }; INSERT INTO secrets { id: 1, word: "swordfish" };
		REMEMBER acme.mood = "calm"; CONNECT a TO b AS likes; REMEMBER x.y = 1 DERIVED FROM secrets(1);
		REGISTER AGENT bot; REGISTER AGENT other; ASSIGN TASK "mine" TO bot; ASSIGN TASK "theirs" TO other; BRANCH owners; USE BRANCH main`)
	bot := e.session("bot", true)
	do(t, bot, `FIND RECORDS IN secrets`) // as before any of this

	e.fails(`GRANT READ ON orders TO bot`, "already do everything")
	e.fails(`REVOKE READ ON orders FROM bot`, "REVOKE ALL FROM bot first")
	e.fails(`REVOKE ALL FROM user`, "looks after the database")
	e.fails(`REVOKE ALL FROM nobody`, "not registered")
	e.has(`REVOKE ALL FROM bot`, "do nothing until something is granted")
	e.fails(`GRANT READ ON nothing TO bot`, "does not exist")

	refused := func(qs ...string) {
		t.Helper()
		for _, q := range qs {
			fails(t, bot, q, "bot")
			if _, err := bot.Exec(q); !strings.Contains(err.Error(), "permission") && !strings.Contains(err.Error(), "may only") && !strings.Contains(err.Error(), "locked") {
				t.Errorf("%s: %v", q, err)
			}
		}
	}
	everything := []string{
		`FIND RECORDS IN orders`, `SELECT * FROM orders`, `INSERT INTO orders { id: 9 }`, `UPDATE orders SET total = 1 ALL`, `REMOVE FROM orders ALL`,
		`RECALL *`, `RECALL acme`, `WHY k1`, `HISTORY k1`, `IMPACT k1`, `IMPACT secrets(1)`, `REMEMBER a.b = 1`, `DECIDE "x" BECAUSE k1`, `REVISE k1 TO 2`,
		`CONFIRM k1`, `VALIDATE k1`, `INVALIDATE k1`, `EMBED k1 AS [1, 2]`, `RECONCILE acme.mood`,
		`TRACE FROM a`, `PATH FROM a TO b`, `CONNECT a TO c AS likes`, `DISCONNECT a FROM b AS likes`,
		`INSPECT GRAPH`, `INSPECT ENTITIES`, `INSPECT CONFLICTS`, `INSPECT DECISIONS`, `INSPECT SOURCES`, `INSPECT DATABASE`, `INSPECT MERGE owners`,
		`EXPLAIN FIND RECORDS IN orders`, `EXPLAIN ANALYZE FIND RECORDS IN orders`, `EXPLAIN UPDATE orders SET total = 1 WHERE id = 1`, `EXPLAIN RECALL *`, `EXPLAIN TRACE FROM a`,
		`CREATE COLLECTION mine WITH SCHEMA { id: INT PRIMARY KEY }`, `DROP COLLECTION orders`, `CREATE INDEX i ON orders (total)`, `ALTER COLLECTION orders DROP FIELD total`,
		`REGISTER AGENT friend`, `ASSIGN TASK "x" TO bot`, `GRANT ALL TO bot`, `REVOKE ALL FROM other`, `LIMIT AGENT bot NONE`, `CREATE TOKEN FOR bot`, `BACKUP TO "/x"`,
		`PRUNE HISTORY BEFORE "2020-01-01"`, `MERGE owners`, `DISCARD BRANCH owners`, `USE AGENT other`,
	}
	refused(everything...)

	e.has(`GRANT READ ON orders TO bot; GRANT WRITE ON customers TO bot`, "write customers, read orders")
	has := func(q, want string) {
		t.Helper()
		rs, err := bot.Exec(q)
		if err != nil || !strings.Contains(text(rs), want) {
			t.Errorf("%s: %v %s", q, err, text(rs))
		}
	}
	has(`FIND RECORDS IN orders`, "5")
	// Ways of reaching a collection through one that may be read.
	refused(`FIND customer.name IN orders`, `FIND id IN orders WHERE customer.name = "Acme"`, `FIND id IN orders ORDER BY customer.name`,
		`FIND COUNT(*), customer.name IN orders GROUP BY customer.name`, `FIND SUM(customer.id + 1) IN orders`,
		`FIND COUNT(*) IN orders HAVING MAX(customer.name) = "Acme"`,
		`SELECT * FROM orders o JOIN secrets s ON s.id = o.id`, `SELECT * FROM orders o LEFT JOIN secrets s ON s.id = o.id`,
		`SELECT id FROM orders WHERE id IN (SELECT id FROM secrets)`, `SELECT id FROM orders WHERE total > (SELECT MAX(id) FROM secrets WHERE word = 'swordfish')`,
		`SELECT id FROM orders UNION SELECT id FROM secrets`, `SELECT COUNT(*) FROM orders HAVING COUNT(*) > (SELECT MAX(id) FROM secrets)`,
		`SELECT o.id FROM orders o JOIN orders p ON p.id = (SELECT MAX(id) FROM secrets)`, `EXPLAIN SELECT id FROM orders WHERE id IN (SELECT id FROM secrets)`,
		`FIND RECORDS IN customers`)
	// What changes a collection but may not read it.
	do(t, bot, `INSERT INTO customers { id: 2, name: "New" }; UPDATE customers SET region = 1 ALL`)
	refused(`UPDATE customers SET name = "x" WHERE id = 1`, `UPDATE customers SET name = region.name ALL`, `REMOVE FROM customers WHERE name = "Acme"`)
	e.has(`GRANT READ ON customers TO bot`)
	has(`FIND customer.name IN orders`, "Acme")
	refused(`FIND customer.region.name IN orders`, `UPDATE customers SET name = region.name ALL`, `UPDATE customers SET name = "x" WHERE region.name = "North"`,
		`UPDATE customers SET name = "x" WHERE id IN (SELECT id FROM secrets)`)

	// Knowledge, and the records that it rests on.
	e.has(`GRANT READ, WRITE ON KNOWLEDGE, RELATIONS TO bot`)
	has(`RECALL acme`, "calm")
	has(`TRACE FROM a`, "b")
	refused(`REMEMBER a.b = 1 DERIVED FROM secrets(1)`, `DECIDE "x" BECAUSE secrets(1)`, `REVISE k1 TO 2 DERIVED FROM secrets(1)`, `IMPACT secrets(1)`)
	do(t, bot, `REMEMBER a.b = 1 DERIVED FROM orders(1)`)
	rs, err := bot.Exec(`WHY k2`)
	if out := text(rs); err != nil || strings.Contains(out, "swordfish") || !strings.Contains(out, "not permitted") {
		t.Errorf("WHY: %v %s", err, out)
	}
	e.has(`WHY k2`, "swordfish")

	// It sees what concerns it.
	for q, not := range map[string]string{`INSPECT AGENTS`: "other", `INSPECT TASKS`: "theirs", `INSPECT COLLECTIONS`: "secrets"} {
		if rs, err := bot.Exec(q); err != nil || strings.Contains(text(rs), not) || len(rs[0].Rows) == 0 {
			t.Errorf("%s: %v %s", q, err, text(rs))
		}
	}
	rs, err = bot.Exec(`INSPECT TASKS`)
	if err != nil {
		t.Fatal(err)
	}
	task := rs[0].Rows[0][0].(string)
	do(t, bot, `RESUME `+task+`; CHECKPOINT `+task+` STATE "half"; BRANCH bots; INSERT INTO customers { id: 3 }; USE BRANCH main; DISCARD BRANCH bots`)
	refused(`DISCARD BRANCH owners`, `MERGE owners`)

	// Changes apply to open sessions, and inside transactions once they are committed.
	e.has(`REVOKE READ ON orders FROM bot`, "read and write customers")
	refused(`FIND RECORDS IN orders`)
	e.has(`BEGIN; GRANT READ ON orders TO bot; ROLLBACK`)
	refused(`FIND RECORDS IN orders`)
	do(t, bot, `BEGIN CONCURRENT; INSERT INTO customers { id: 50 }`)
	e.has(`REVOKE WRITE ON customers FROM bot`)
	fails(t, bot, `COMMIT`, "permission")

	// A new collection does not inherit what was granted on an old one of its name.
	e.has(`GRANT READ ON secrets TO bot; DROP COLLECTION secrets; CREATE COLLECTION secrets WITH SCHEMA { id: INT PRIMARY KEY }`)
	refused(`FIND RECORDS IN secrets`)

	if f, _ := e.db.eng.Format(); f != engine.Newest {
		t.Errorf("format %d, so an earlier version would open it and let bot do everything", f)
	}
	e.has(`GRANT ALL TO bot`, "do everything")
	do(t, bot, `FIND RECORDS IN secrets; INSPECT DATABASE`)
}

func TestSpaceLimit(t *testing.T) {
	e := setup(t)
	e.has(`CREATE COLLECTION c WITH SCHEMA { id: INT PRIMARY KEY, t: TEXT }; REGISTER AGENT bot; REGISTER AGENT free`)
	if f, _ := e.db.eng.Format(); f == engine.Newest {
		t.Error("the format is raised before anything needs it")
	}
	e.has(`LIMIT AGENT bot TO 1 MB, 1000000 STATEMENTS PER MINUTE`, "1 MB")
	bot, free := e.session("bot", true), e.session("free", true)
	big := strings.Repeat("x", 1000)
	add := func(s *Session, id int) error {
		_, err := s.Exec(`INSERT INTO c { id: $1, t: $2 }`, id, big)
		return err
	}
	for i := range 2000 { // does not count for bot
		if err := add(free, 100_000+i); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	var err error
	for ; n < 3000 && err == nil; n++ {
		err = add(bot, n)
	}
	if err == nil || !strings.Contains(err.Error(), "limit of 1 MB of space") {
		t.Fatalf("after %d: %v", n, err)
	}
	if n < 500 || n > 1100 {
		t.Errorf("%d records of 1 kB fit in 1 MB", n)
	}
	e.has(`INSPECT AGENTS`, "1 MB (1.0 MB used)")
	e.has(`FIND COUNT(*) IN c WHERE id < 100000`, fmt.Sprint(n-1)) // the refused one was not saved
	fails(t, bot, `BEGIN; REMEMBER a.b = "`+strings.Repeat("word ", 4000)+`"; COMMIT`, "limit of 1 MB")
	fails(t, bot, `BEGIN CONCURRENT; REMEMBER a.b = "`+strings.Repeat("word ", 4000)+`"; COMMIT`, "limit of 1 MB")
	do(t, bot, `FIND id IN c LIMIT 1`)
	if err := add(free, 1); err == nil { // the same key
		t.Fatal("no error")
	}
	if err := add(free, 200_000); err != nil {
		t.Fatal(err)
	}
	do(t, bot, `REMOVE FROM c WHERE id < 400`)
	if err := add(bot, 1); err != nil {
		t.Errorf("after making room: %v", err)
	}
	// A larger limit keeps the count, and none ends it.
	e.has(`LIMIT AGENT bot TO 2 MB`)
	e.has(`INSPECT AGENTS`, "2 MB (0.")
	e.has(`LIMIT AGENT bot NONE; LIMIT AGENT bot TO 1 GB; INSPECT AGENTS`, "1 GB (0.0 MB used)")
}
