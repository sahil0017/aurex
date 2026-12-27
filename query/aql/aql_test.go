package aql

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

var good = []string{
	`REMEMBER acme.revenue = 1.5 AS FACT CONFIDENCE 1 SOURCE "s" EVIDENCE "a", "b" VALID FROM "2026-01-01" VALID UNTIL "2027-01-01" DERIVED FROM k1, K2 NOTE "n"`,
	`remember "Acme Corp"."net worth" has 'it''s big'`,
	`RECALL * MATCHING "x" WHERE NOT (confidence > 0.5 OR kind = "fact") AND note IS NOT NULL AS OF k3 VALID AT "2026-01-01" REQUIRE EVIDENCE INCLUDE STALE BUDGET 100 TOKENS LIMIT 5`,
	`DECIDE "go" BECAUSE k1, k2 NOTE "n"`,
	`REVISE k1 TO -3 AS OBSERVATION BECAUSE "x"; VALIDATE k1; CONFIRM k1; INVALIDATE k1 AS WRONG BECAUSE "y"`,
	`WHY k1 AS OF "2026-01-01T00:00:00Z"; IMPACT k1; HISTORY k1; RECONCILE a.b PREFER k1 BECAUSE "z"`,
	`BRANCH research-01 FROM main; MERGE research-01 PREFER TARGET; DISCARD BRANCH x; USE BRANCH main; USE AGENT a`,
	`REGISTER AGENT bot SANDBOXED; ASSIGN TASK "t" TO bot; RESUME t1; CHECKPOINT t1 STATE "{}"; COMPLETE t1 RESULT "r"`,
	`CREATE COLLECTION c WITH SCHEMA { id: INT PRIMARY KEY, n: TEXT NOT NULL }; INSERT INTO c {id: 1, n: "x"}, {id: 2, n: NULL}`,
	`FIND a, b IN c WHERE a >= 1 ORDER BY b DESC LIMIT 3; UPDATE c SET a = 1, b = TRUE ALL; REMOVE FROM c WHERE a CONTAINS "x"; DROP COLLECTION c`,
	`CREATE COLLECTION o WITH SCHEMA { id: INT PRIMARY KEY, c: INT NOT NULL REFERENCES "my c" ON REMOVE SET NULL, d: INT REFERENCES o ON REMOVE CASCADE, e: INT REFERENCES o ON REMOVE REFUSE }`,
	`CREATE INDEX i ON o (c, d); CREATE UNIQUE INDEX j ON o (e); DROP INDEX i ON o; IMPACT o(1); IMPACT "my c"("x"); DECIDE "d" BECAUSE o(1), k2`,
	`EXPLAIN FIND id, c.d.name IN o WHERE c.name = "x" ORDER BY c.name; EXPLAIN ANALYZE RECALL *; EXPLAIN REMOVE FROM o ALL`,
	"-- comment\n;;INSPECT MERGE x; INSPECT DATABASE; BEGIN; COMMIT; ROLLBACK; HELP -- end",
	`FIND a.b AS x, count(*), SUM(a.b) AS "the sum", COUNT(DISTINCT distinct), COUNT(distinct) IN c WHERE a = 1 GROUP BY a.b, d HAVING x > 1 AND MAX(e) < 2 ORDER BY "the sum" DESC LIMIT 1`,
	`FIND count, sum IN c ORDER BY count; INSERT INTO c {a: $1}`,
	``,
}

func TestParseGood(t *testing.T) {
	for _, s := range good {
		var args Args
		if strings.Contains(s, "$1") {
			args = Args{"1": Value{int64(1)}}
		}
		if _, err := ParseWith(s, args); err != nil {
			t.Errorf("%s\n%v", s, err)
		}
	}
	got, err := Parse(`REMEMBER "Acme Corp".x HAS 'it''s' CONFIDENCE 1`)
	one := 1.0
	want := []Statement{Remember{Subject: "Acme Corp", Attribute: "x", Many: true, Value: Value{"it's"}, Details: Details{Confidence: &one}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestParseErrors(t *testing.T) {
	for in, want := range map[string]string{
		"RECALL *;\n  RECAL x":                       `line 2, column 3: expected a statement (try HELP), found "RECAL"`,
		`REMEMBER a = 1`:                             "column 12: expected .",
		`REMEMBER a.b = "x`:                          "column 16: string is not closed",
		`REMEMBER a.b = NULL`:                        "needs a value",
		`REMEMBER a.b = 1 CONFIDENCE 1.1`:            "from 0 to 1",
		`REMEMBER a.b = 1 NOTE "x" NOTE "y"`:         "given twice",
		`REMEMBER a.b = 1 VALID FROM "tomorrow"`:     "as a time",
		`REMEMBER a.b = 99999999999999999999`:        "out-of-range",
		`REMEMBER a.b = 1e999`:                       "out-of-range",
		`WHY 12`:                                     "a claim id such as k12",
		`EXPLAIN ANALYZE REMOVE FROM c ALL`:          "only with FIND, RECALL, TRACE and PATH",
		`EXPLAIN BEGIN`:                              "EXPLAIN works with",
		`EXPLAIN EXPLAIN FIND a IN c`:                "EXPLAIN works with",
		`REMEMBER a.b = 1 DERIVED FROM c(1`:          "expected )",
		`CREATE INDEX i ON c ()`:                     "a field name",
		`REMOVE FROM c`:                              "expected WHERE, or ALL",
		`UPDATE c SET a = 1`:                         "expected WHERE, or ALL",
		`RECALL a WHERE x = NULL`:                    "use IS NULL",
		`RECALL a b`:                                 "expected ;",
		`FIND COUNT(`:                                "a field name",
		`FIND COUNT(DISTINCT`:                        "expected )",
		`FIND SUM(*) IN c`:                           "a field name",
		`FIND FOO(a) IN c`:                           "one of COUNT, SUM",
		`FIND a IN c WHERE SUM(b) > 1`:               "in HAVING",
		`RECALL a WHERE COUNT(*) > 1`:                "in HAVING",
		`FIND a AS x, b AS x IN c`:                   "given twice",
		`RECALL a LIMIT 0`:                           "positive whole number",
		`INSERT INTO c {a: 1, a: 2}`:                 "given twice",
		"RECALL \"a\x00b\"":                          "NUL",
		`RECALL a WHERE ` + strings.Repeat("(", 1e5): "too deeply",
	} {
		_, err := Parse(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.60q: got %v, want %q", in, err, want)
		}
	}
}

func TestThreeValuedConditions(t *testing.T) {
	row := map[string]Value{"a": {int64(5)}, "s": {"Hello"}}
	for cond, want := range map[string]Truth{
		`a = 5.0`: True, `a > 5`: False, `missing = 1`: Unknown, `NOT missing = 1`: Unknown,
		`missing = 1 OR a = 5`: True, `missing = 1 AND a = 6`: False, `missing IS NULL`: True,
		`s CONTAINS "ELL"`: True, `s = 1`: Unknown, `a = 1 OR a = 5 AND s = "x"`: False,
	} {
		st, err := Parse("RECALL * WHERE " + cond)
		if err != nil {
			t.Fatal(err)
		}
		if got := st[0].(Recall).Where.Eval(func(f string) Value { return row[f] }); got != want {
			t.Errorf("%s = %d, want %d", cond, got, want)
		}
	}
}

func TestValueRoundTrip(t *testing.T) {
	for _, v := range []any{nil, true, int64(1<<63 - 1), 20.0, 1e300, "é\"\n"} {
		b, err := json.Marshal(Value{v})
		if err != nil {
			t.Fatal(err)
		}
		var got Value
		if err := json.Unmarshal(b, &got); err != nil || got.V != v {
			t.Errorf("%v became %v (%v)", v, got.V, err)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range good {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		ParseWith(s, Args{"1": Value{"x"}, "a": Value{nil}, "v": []float32{1}}) // must not panic or hang
		Parse(s)
		if toks, err := lex(s); err == nil {
			for _, tok := range toks {
				if tok.kind == str && tok.text != "" { // rendered names must read back
					back, err := lex(Name(tok.text))
					if err != nil || len(back) != 2 || back[0].text != tok.text {
						t.Fatalf("Name(%q) = %s", tok.text, Name(tok.text))
					}
				}
			}
		}
	})
}
