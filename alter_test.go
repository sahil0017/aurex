package aurex

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
)

func TestAlterCollection(t *testing.T) {
	e := setup(t)
	e.has(shop)
	e.has(`ALTER COLLECTION customers ADD FIELD email: TEXT; FIND email IN customers WHERE id = 1`, "added field email to customers", "<nil>")
	e.has(`ALTER COLLECTION customers ADD FIELD level: INT NOT NULL FILL 3; FIND COUNT(*) IN customers WHERE level = 3`, "3\n")
	e.has(`ALTER COLLECTION orders ADD FIELD region: TEXT REFERENCES regions ON REMOVE SET NULL FILL "eu"; FIND id IN orders WHERE region.name = "Europe"`, "3 records")
	e.has(`REMOVE FROM regions WHERE code = "eu"; FIND COUNT(*) IN orders WHERE region IS NULL`, "3\n")
	e.has(`CREATE INDEX t ON customers (tier, name); ALTER COLLECTION customers RENAME FIELD tier TO rank; INSPECT COLLECTIONS`, "t (rank, name)", "!tier:")
	e.has(`EXPLAIN FIND id IN customers WHERE rank = 1`, "index t")
	e.has(`FIND id IN customers WHERE rank = 1`, "1\n1 record")
	// Renaming a reference keeps its rule and its index, and the old name is free again.
	e.has(`ALTER COLLECTION orders RENAME FIELD customer TO buyer; FIND buyer.name IN orders WHERE id = 10`, "Acme")
	e.fails(`REMOVE FROM customers WHERE id = 1`, "through buyer")
	e.has(`ALTER COLLECTION orders ADD FIELD customer: INT REFERENCES customers; INSPECT DATABASE`, "intact")
	e.has(`ALTER COLLECTION orders DROP FIELD customer; ALTER COLLECTION orders DROP FIELD buyer; REMOVE FROM customers WHERE id = 1; INSPECT DATABASE`, "removed 1 record", "intact")
	e.has(`ALTER COLLECTION customers RENAME FIELD id TO number; FIND number IN customers`, "2\n3\n")
	for q, want := range map[string]string{
		`ALTER COLLECTION nope DROP FIELD a`:                                        "nope does not exist",
		`ALTER COLLECTION customers DROP FIELD nope`:                                "no field nope",
		`ALTER COLLECTION customers DROP FIELD number`:                              "primary key cannot be dropped",
		`ALTER COLLECTION customers DROP FIELD rank`:                                "index t uses rank; DROP INDEX t ON customers first",
		`ALTER COLLECTION customers ADD FIELD name: TEXT`:                           "already has a field name",
		`ALTER COLLECTION customers RENAME FIELD rank TO name`:                      "already has a field name",
		`ALTER COLLECTION customers ADD FIELD x: INT PRIMARY KEY`:                   "one primary key",
		`ALTER COLLECTION customers ADD FIELD x: INT NOT NULL`:                      "add FILL",
		`ALTER COLLECTION customers ADD FIELD x: INT FILL "a"`:                      "cannot hold",
		`ALTER COLLECTION customers ADD FIELD x: INT REFERENCES regions`:            "is INT but",
		`ALTER COLLECTION customers ADD FIELD x: TEXT REFERENCES regions FILL "zz"`: "does not exist",
		`ALTER COLLECTION customers CHANGE FIELD x`:                                 "expected ADD, RENAME, DROP",
	} {
		e.fails(q, want)
	}
	e.has(`INSPECT DATABASE; INSPECT COLLECTIONS`, "intact", "!x:")
	e.has(`BEGIN; ALTER COLLECTION customers ADD FIELD gone: INT; INSERT INTO customers {number: 9, level: 1, gone: 1}; ROLLBACK`)
	e.fails(`FIND gone IN customers`, "no field gone")
	e.has(`BEGIN; ALTER COLLECTION customers ADD FIELD kept: INT; INSERT INTO customers {number: 9, level: 1, kept: 5}; COMMIT; FIND kept IN customers WHERE number = 9`, "5\n")
	// Another session sees the change at once.
	s := e.session("user", false)
	do(t, s, `FIND kept IN customers`)
	e.has(`ALTER COLLECTION customers RENAME FIELD kept TO found`)
	fails(t, s, `FIND kept IN customers`, "no field kept")
	contains(t, "", do(t, s, `FIND found IN customers WHERE number = 9`), []string{"5\n"})
}

func TestAlterMakesClaimsStale(t *testing.T) {
	e := setup(t)
	e.has(`CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, a: INT, b: INT}; INSERT INTO c {id: 1, a: 1}, {id: 2, b: 1};
		REMEMBER x.y = 1 DERIVED FROM c(1); REMEMBER x.z = 1 DERIVED FROM c(2)`)
	e.has(`ALTER COLLECTION c ADD FIELD d: INT; RECALL x`, "!stale", "2 claims")
	e.has(`ALTER COLLECTION c DROP FIELD b; RECALL x`, "now stale", "x.y = 1", "1 claim")
}

// Records from before the binary format are read by the names of their fields.
func TestAlterOldRecords(t *testing.T) {
	e := setup(t)
	e.has(`CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, a: INT, b: TEXT}; INSERT INTO c {id: 1, a: 5, b: "x"}`)
	err := e.db.eng.Update(func(tx *engine.Tx) error {
		c, err := tx.Collection("rec/c")
		if err != nil {
			return err
		}
		var key []byte
		c.Scan(nil, nil, func(k, _ []byte) error { key = k; return nil })
		return kv.PutBytes(tx, "rec/c", string(key), []byte(`{"id":1,"a":5,"b":"x"}`))
	})
	if err != nil {
		t.Fatal(err)
	}
	e.has(`FIND a, b IN c`, "5 x")
	e.has(`ALTER COLLECTION c RENAME FIELD a TO z; FIND z, b IN c`, "5 x")
}

// Random changes to fields, compared with a model of what each record should hold.
func TestAlterAgainstModel(t *testing.T) {
	for seed := range int64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			e, rng := setup(t), rand.New(rand.NewSource(seed))
			e.has(`CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY}`)
			fields, model, next := []string{}, []map[string]int{}, 0
			for range 120 {
				switch k := rng.Intn(6); {
				case k < 2 && len(fields) < 25:
					name := fmt.Sprintf("f%d", next)
					next++
					q := `ALTER COLLECTION c ADD FIELD ` + name + `: INT`
					if rng.Intn(3) == 0 {
						q += " REFERENCES c ON REMOVE SET NULL"
					}
					if len(model) > 0 && rng.Intn(2) == 0 {
						v := rng.Intn(len(model))
						q += fmt.Sprintf(" FILL %d", v)
						for _, r := range model {
							r[name] = v
						}
					}
					e.has(q)
					fields = append(fields, name)
				case k == 2 && len(fields) > 0:
					i := rng.Intn(len(fields))
					e.has(`ALTER COLLECTION c DROP FIELD ` + fields[i])
					for _, r := range model {
						delete(r, fields[i])
					}
					fields = append(fields[:i:i], fields[i+1:]...)
				case k == 3 && len(fields) > 0:
					i, name := rng.Intn(len(fields)), fmt.Sprintf("f%d", next)
					next++
					e.has(`ALTER COLLECTION c RENAME FIELD ` + fields[i] + ` TO ` + name)
					for _, r := range model {
						if v, ok := r[fields[i]]; ok {
							r[name] = v
							delete(r, fields[i])
						}
					}
					fields[i] = name
				default:
					r := map[string]int{"id": len(model)}
					parts := []string{fmt.Sprintf("id: %d", len(model))}
					for _, f := range fields {
						if rng.Intn(2) == 0 {
							r[f] = rng.Intn(len(model) + 1)
							parts = append(parts, fmt.Sprintf("%s: %d", f, r[f]))
						}
					}
					model = append(model, r)
					e.has(`INSERT INTO c {` + strings.Join(parts, ", ") + `}`)
				}
				want := ""
				for _, r := range model {
					row := []any{r["id"]}
					for _, f := range fields {
						if v, ok := r[f]; ok {
							row = append(row, v)
						} else {
							row = append(row, nil)
						}
					}
					want += fmt.Sprintln(strings.Trim(fmt.Sprint(row), "[]"))
				}
				if got := do(t, e.s, `FIND `+strings.Join(append([]string{"id"}, fields...), ", ")+` IN c`); !strings.HasPrefix(got, want) {
					t.Fatalf("got\n%s\nwant\n%s", got, want)
				}
				e.has(`INSPECT DATABASE`, "intact")
			}
		})
	}
}
