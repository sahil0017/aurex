package aurex

import (
	"strings"
	"testing"
)

func TestCalculations(t *testing.T) {
	e := setup(t)
	do(t, e.s, `CREATE TABLE c (id INT PRIMARY KEY, name TEXT, cut DECIMAL(4, 3));
		CREATE TABLE l (id INT PRIMARY KEY, c INT REFERENCES c, price DECIMAL(10, 2), n INT, w FLOAT, note TEXT);
		INSERT INTO c (id, name, cut) VALUES (1, 'a', 0.125), (2, 'b', NULL);
		INSERT INTO l (id, c, price, n, w, note) VALUES (1, 1, 12.35, 3, 0.5, 'x'), (2, 2, 0.10, 0, NULL, 'y'), (3, 1, -7.05, 9223372036854775807, 2, 'z')`)
	for q, want := range map[string]string{
		`SELECT price * 3, price * 1.5, price + 1, price - 0.005, price / 2, -price FROM l WHERE id = 1`:  "37.05 18.525 13.35 12.345 6.175 -12.35",
		`SELECT n / 2, n % 2, n * 1.5, 7 - 2 * 3 + n, (n + 1) * 2 FROM l WHERE id = 1`:                    "1 1 4.5 4 8",
		`SELECT price / n, n / n, n % n, w + 1 FROM l WHERE id = 2`:                                       "<nil> <nil> <nil> <nil>",
		`SELECT price * c.cut FROM l WHERE id = 1`:                                                        "1.54375",
		`SELECT l.price * c.cut AS x FROM l JOIN c ON c.id = l.c AND l.price * 2 > c.cut`:                 "1.54375",
		`FIND SUM(price * 2) AS s, COUNT(*) IN l WHERE price * 2 > 0`:                                     "24.90 2",
		`SELECT id FROM l WHERE price > (SELECT AVG(price) FROM l) ORDER BY id`:                           "1",
		`SELECT id FROM l WHERE price IN (SELECT price FROM l WHERE n < 5) ORDER BY id`:                   "1\n2",
		`SELECT id FROM l WHERE n > (SELECT n FROM l WHERE id = 99)`:                                      "0 records",
		`SELECT id FROM l WHERE NOT n > (SELECT n FROM l WHERE id = 99)`:                                  "0 records",
		`SELECT id FROM l WHERE id IN (SELECT id FROM l WHERE id > 99)`:                                   "0 records",
		`SELECT id FROM l WHERE c IN (FIND id IN c WHERE name = "b" UNION SELECT id FROM c WHERE id = 7)`: "2",
		`SELECT n FROM l WHERE id < 3 UNION SELECT price FROM l WHERE id = 2 ORDER BY n DESC`:             "3.00\n0.10\n0.00",
		`SELECT (n + 1) * 2 AS k, COUNT(*) FROM l WHERE id < 3 GROUP BY 1 ORDER BY k DESC`:                "8 1\n2 1",
	} {
		if got := strings.TrimSpace(do(t, e.s, q)); !strings.HasPrefix(got+"\n", want+"\n") {
			t.Errorf("%s\ngot  %q\nwant %q", q, got, want)
		}
	}
	for q, want := range map[string]string{
		`SELECT n + 1 FROM l`:                "too large",
		`SELECT n * n FROM l`:                "too large",
		`SELECT note + 1 FROM l`:             "note is TEXT",
		`SELECT price % 2 FROM l`:            "whole numbers",
		`SELECT n / 0 + (1 / 0) FROM l`:      "divides by zero",
		`SELECT n-1 FROM l`:                  "spaces around the -",
		`SELECT id FROM l WHERE SUM(n) > 1`:  "HAVING",
		`SELECT n + 1 FROM l GROUP BY n`:     "",
		`SELECT price + 1 FROM l GROUP BY n`: "has many values",
		`SELECT id FROM l WHERE id IN (SELECT id FROM c c2 WHERE c2.id = l.id)`: "run by itself",
		`SELECT id FROM l WHERE id = (SELECT id FROM l)`:                        "3 values",
		`SELECT id FROM l UNION SELECT id, n FROM l`:                            "return 1 and 2 fields",
		`SELECT id FROM l UNION SELECT note FROM l`:                             "one is INT and the other TEXT",
		`SELECT id FROM l UNION SELECT id FROM c ORDER BY nope`:                 "no result nope",
		`UPDATE l SET id = id + 1 ALL`:                                          "primary key",
		`UPDATE l SET n = note ALL`:                                             "cannot hold",
		`UPDATE l SET n = 1, n = n + 1 ALL`:                                     "twice",
	} {
		_, err := e.s.Exec(q)
		if want == "" && q != "" { // it overflows for one group, but the query itself is right
			want = "too large"
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", q, err, want)
		}
	}

	// Every value comes from the record as it was, and money is rounded.
	do(t, e.s, `UPDATE l SET n = n + 1, w = n, price = price * 1.1, note = c.name WHERE id = 1`)
	if got := do(t, e.s, `SELECT price, n, w, note FROM l WHERE id = 1`); !strings.HasPrefix(got, "13.59 4 3 a") {
		t.Error(got) // 13.585 is rounded away from zero
	}
	do(t, e.s, `UPDATE l SET price = price * 0.9 WHERE id = 3`)
	if got := do(t, e.s, `SELECT price FROM l WHERE id = 3`); !strings.HasPrefix(got, "-6.35") {
		t.Error(got) // -6.345
	}
	// A branch sees its own records in all of this.
	do(t, e.s, `BRANCH x; UPDATE l SET n = n * 10 WHERE id IN (SELECT id FROM l WHERE id = 1)`)
	if got := do(t, e.s, `SELECT n + 1 FROM l WHERE n = (SELECT MAX(n) FROM l WHERE id < 3)`); !strings.HasPrefix(got, "41") {
		t.Error(got)
	}
	do(t, e.s, `USE BRANCH main`)
	if got := do(t, e.s, `SELECT n FROM l WHERE id = 1; INSPECT DATABASE`); !strings.HasPrefix(got, "4\n") || !strings.Contains(got, "intact") {
		t.Error(got)
	}
	// COMMIT runs the statements again, so an inner query is asked again.
	a, b := e.session("user", false), e.session("user", false)
	do(t, a, `BEGIN CONCURRENT; UPDATE l SET n = 7 WHERE id IN (SELECT id FROM l WHERE note = 'y')`)
	do(t, b, `UPDATE l SET note = 'y' WHERE id = 1`)
	if _, err := a.Exec(`COMMIT`); err == nil {
		t.Error("a transaction was saved though its inner query finds something else now")
	}
	do(t, a, `BEGIN CONCURRENT; UPDATE l SET n = n + 1 WHERE id = 2`)
	do(t, b, `UPDATE l SET n = n + 5 WHERE id = 2`)
	do(t, a, `COMMIT`) // the result is the same, and adds to what is there now
	if got := do(t, e.s, `SELECT n FROM l WHERE id = 2`); !strings.HasPrefix(got, "6\n") {
		t.Error(got)
	}
}
