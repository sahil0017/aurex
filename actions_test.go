package aurex

import (
	"fmt"
	"math/big"
	"math/rand"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

func TestActions(t *testing.T) {
	e := setup(t)
	e.has(`ASSIGN TASK "send invoices" TO user`, "t1")
	e.fails(`START ACTION "mail 1" FOR t1`, "RESUME t1 in this session first")
	e.has(`RESUME t1; START ACTION "mail 1" FOR t1`, "true started", "do it now")
	key := strings.Fields(do(t, e.s, `INSPECT ACTIONS`))
	e.has(`FINISH ACTION "mail 1" FOR t1 RESULT "id 88"; START ACTION "mail 1" FOR t1`, "false finished id 88", "already done")
	e.has(`START ACTION "mail 1" FOR t1 AGAIN`, "false finished") // AGAIN never repeats what is known to be done
	e.has(`FINISH ACTION "mail 1" FOR t1`, "finished")            // saying so twice is harmless
	e.has(`INSPECT ACTIONS FOR t1`, "id 88")
	e.fails(`FAIL ACTION "mail 1" FOR t1`, "already finished")
	e.has(`START ACTION "mail 2" FOR t1; FAIL ACTION "mail 2" FOR t1 BECAUSE "no address"; INSPECT ACTIONS`, "failed 1 no address")
	e.fails(`FINISH ACTION "mail 2" FOR t1`, "already failed")
	e.has(`START ACTION "mail 2" FOR t1`, "true started  2") // a failure can simply be retried
	e.has(`START ACTION "mail 3" FOR t1`)

	// The worker stops. The next one learns what is done and what is not certain.
	s := e.session("user", false)
	contains(t, "", do(t, s, `RESUME t1`), []string{`find out whether they happened: "mail 2", "mail 3"`})
	contains(t, "", do(t, s, `START ACTION "mail 1" FOR t1`), []string{"false finished"})
	contains(t, "", do(t, s, `START ACTION "mail 3" FOR t1`), []string{"false unsure", "may or may not"})
	contains(t, "", do(t, s, `START ACTION "mail 3" FOR t1 AGAIN`), []string{"true started  2"})
	e.fails(`FINISH ACTION "mail 3" FOR t1`, "resumed by another session")
	e.fails(`START ACTION "mail 4" FOR t1`, "resumed by another session")
	if again := do(t, s, `INSPECT ACTIONS`); !strings.Contains(again, key[len(key)-3]) {
		t.Fatalf("the key %s changed: %s", key[len(key)-3], again)
	}
	fails(t, s, `BEGIN; START ACTION "mail 5" FOR t1`, "cannot be used inside BEGIN")
	fails(t, s, `FINISH ACTION "mail 5" FOR t1`, "not started")
	fails(t, s, `START ACTION "" FOR t1`, "must have 1 to")
	fails(t, s, `START ACTION "`+strings.Repeat("x", 501)+`" FOR t1`, "must have 1 to")
	fails(t, s, `INSPECT ACTIONS FOR t9`, "does not exist")
	do(t, s, `BEGIN; FINISH ACTION "mail 3" FOR t1; CHECKPOINT t1 STATE "3 sent"; COMMIT`)
	contains(t, "", do(t, s, `COMPLETE t1`), []string{`not known whether these happened: "mail 2"`})
	fails(t, s, `START ACTION "mail 6" FOR t1`, "already done")
}

// A worker mails each of ten people, while power cuts stop it at every disk operation.
// The world outside keeps what was sent. Nobody may be mailed twice without the database
// having said that it was not sure.
func TestActionsSurviveCrashes(t *testing.T) {
	const people = 10
	open := func(fs vfs.FS) (*DB, error) { return Open("/db", Options{Engine: engine.Options{FS: fs}}) }
	work := func(db *DB, sent, unsure map[string]int) error {
		s, err := db.Session("user", false)
		if err != nil {
			return err
		}
		defer s.Close()
		if _, err := s.Exec(`RESUME t1`); err != nil {
			return err
		}
		for i := range people {
			name := fmt.Sprint("mail ", i)
			r, err := s.Exec(`START ACTION $1 FOR t1`, name)
			if err != nil {
				return err
			}
			if r[0].Rows[0][1] == "unsure" {
				unsure[name]++
				if r, err = s.Exec(`START ACTION $1 FOR t1 AGAIN`, name); err != nil {
					return err
				}
			}
			if r[0].Rows[0][0] == true {
				sent[name]++
			}
			if _, err := s.Exec(`FINISH ACTION $1 FOR t1`, name); err != nil {
				return err
			}
		}
		return nil
	}
	cuts := 0
	for at := 1; ; at++ {
		fs := vfs.NewMem()
		db, err := open(fs)
		if err != nil {
			t.Fatal(err)
		}
		s, _ := db.Session("user", false)
		do(t, s, `ASSIGN TASK "mail" TO user`)
		fs.CrashAt(at)
		sent, unsure := map[string]int{}, map[string]int{}
		err = work(db, sent, unsure)
		db.Close()
		if err == nil {
			break
		}
		cuts++
		db, err = open(fs.AfterCrash(rand.New(rand.NewSource(int64(at)))))
		if err != nil {
			t.Fatal(err)
		}
		if err := work(db, sent, unsure); err != nil {
			t.Fatal(err)
		}
		for i := range people {
			name := fmt.Sprint("mail ", i)
			if sent[name] == 0 || sent[name] > 1+unsure[name] {
				t.Fatalf("cut at %d: %s sent %d times, unsure %d", at, name, sent[name], unsure[name])
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if cuts < 2*people {
		t.Fatalf("only %d cuts", cuts)
	}
}

func TestDecimals(t *testing.T) {
	e := setup(t)
	e.has(`CREATE COLLECTION p WITH SCHEMA {id: INT PRIMARY KEY, price: DECIMAL(8, 2), rate: DECIMAL(5,4), whole: DECIMAL(3,0)}; INSPECT COLLECTIONS`, "price: DECIMAL(8,2), rate: DECIMAL(5,4)")
	e.has(`INSERT INTO p {id: 1, price: 19.99, rate: 0.0825}, {id: 2, price: "0.10"}, {id: 3, price: 5}, {id: 4, price: -999999.99, whole: 7}, {id: 5}`)
	e.has(`FIND id, price, rate, whole IN p`, "1 19.99 0.0825 <nil>", "2 0.10", "3 5.00", "4 -999999.99 <nil> 7", "5 <nil>")
	for q, want := range map[string]string{
		`price: 1.999`:              "DECIMAL(8,2) and cannot hold 1.999 exactly",
		`price: 1000000`:            "cannot hold",
		`price: "abc"`:              "not a number",
		`price: TRUE`:               "not a number",
		`price: 1e300`:              "too many digits",
		`whole: 0.5`:                "cannot hold",
		`rate: 12345678901234567.5`: "put it in quotes",
	} {
		e.fails(`INSERT INTO p {id: 9, `+q+`}`, want)
	}
	for _, q := range []string{"DECIMAL", "DECIMAL(2)", "DECIMAL(19,2)", "DECIMAL(4,5)", "DECIMAL(0,0)", "DECIMAL(999999,1)"} {
		e.fails(`CREATE COLLECTION z WITH SCHEMA {id: INT PRIMARY KEY, a: `+q+`}`, "expected")
	}
	e.fails(`CREATE COLLECTION z WITH SCHEMA {id: DECIMAL(4,2) PRIMARY KEY}`, "cannot be the primary key")
	for range 2 { // with and without an index
		for where, want := range map[string]string{
			`price = 5`: "3\n", `price = "5.0"`: "3\n", `price > 4.999`: "1\n3\n", `price < 0.105`: "2\n4\n", `price = 5.001`: "0 records",
			`price BETWEEN 0.1 AND 5`: "2\n3\n", `price IN (19.99, 0.1)`: "1\n2\n", `price != 5`: "1\n2\n4\n", `price IS NULL`: "5\n",
			`price > 100000000`: "0 records", `price < 100000000.001`: "1\n2\n3\n4\n",
		} {
			if out := do(t, e.s, `FIND id IN p WHERE `+where); !strings.HasPrefix(out, want) {
				t.Fatalf("%s: got %s, want %s", where, out, want)
			}
		}
		if !strings.Contains(do(t, e.s, `INSPECT COLLECTIONS`), "by_price") {
			e.has(`CREATE INDEX by_price ON p (price)`)
		}
	}
	e.has(`FIND SUM(price), MIN(price), MAX(price), AVG(price), COUNT(DISTINCT price) IN p WHERE id < 4`, "25.09 0.10 19.99 8.363333333333333 3")
	e.has(`FIND price, COUNT(*) IN p GROUP BY price HAVING SUM(price) >= 0.1 ORDER BY price DESC`, "19.99 1\n5.00 1\n0.10 1\n3 records")
	e.has(`ALTER COLLECTION p ADD FIELD tax: DECIMAL(6,3) FILL 0.5; UPDATE p SET price = 1.5 WHERE id = 5; FIND price, tax IN p WHERE id = 5; INSPECT DATABASE`, "1.50 0.500", "intact")
}

func TestDecimalSumsAreExact(t *testing.T) {
	e, rng := setup(t), rand.New(rand.NewSource(1))
	e.has(`CREATE COLLECTION p WITH SCHEMA {id: INT PRIMARY KEY, k: INT, v: DECIMAL(18,6)}`)
	want := map[int]*big.Int{0: new(big.Int), 1: new(big.Int), 2: new(big.Int)}
	for i := range 3000 {
		n := rng.Int63n(2e15) - 1e15
		want[i%3].Add(want[i%3], big.NewInt(n))
		s := fmt.Sprintf("%d.%06d", abs(n)/1e6, abs(n)%1e6)
		if n < 0 {
			s = "-" + s
		}
		if _, err := e.s.Exec(`INSERT INTO p {id: $1, k: $2, v: $3}`, i, i%3, s); err != nil {
			t.Fatal(err)
		}
	}
	rs, err := e.s.Exec(`FIND k, SUM(v) IN p GROUP BY k; INSPECT DATABASE`)
	if err != nil {
		t.Fatal(err)
	}
	for k, row := range rs[0].Rows {
		if got := strings.Replace(fmt.Sprint(row[1]), ".", "", 1); got != want[k].String() && strings.TrimLeft(strings.Replace(got, "-", "", 1), "0") != strings.TrimPrefix(want[k].String(), "-") {
			t.Errorf("group %d: got %s, want %s", k, got, want[k])
		}
	}
	e.has(`CREATE COLLECTION big WITH SCHEMA {id: INT PRIMARY KEY, v: DECIMAL(18,0)}`)
	for i := range 10 {
		e.has(fmt.Sprintf(`INSERT INTO big {id: %d, v: "999999999999999999"}`, i))
	}
	e.fails(`FIND SUM(v) IN big`, "too large for DECIMAL")
}

func abs(n int64) int64 { return max(n, -n) }
