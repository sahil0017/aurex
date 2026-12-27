// Bench compares AUREX with SQLite on the same data and questions:
//
//	go run ./perf/sqlite
//
// It needs python3, whose standard library includes SQLite. Rounds alternate
// between the two, and both must find the same number of rows.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sahil0017/aurex"
)

const (
	customers = 2_000
	orders    = 20_000
	claims    = 10_000
	relations = 10_000
	nodes     = 5_000
	writers   = 50
	rounds    = 3
	each      = 500 * time.Millisecond
)

// result is one measurement. sqlite.py prints the same.
type result struct {
	Name   string
	Median float64 // ms
	P99    float64
	Rate   float64 // per second, for bulk and concurrent work
	Rows   int     // found by the first 20 questions, to compare answers
}

type side interface {
	round(i int) []result
}

func main() {
	log.SetFlags(0)
	dir, err := os.MkdirTemp("", "aurex-bench")
	check(err)
	defer os.RemoveAll(dir)
	a, load := newAurex(filepath.Join(dir, "aurex"))
	s, sload := newSQLite(dir)
	all := [2]map[string][]result{{}, {}}
	var names []string
	add := func(i int, rs []result) {
		for _, r := range rs {
			if all[i][r.Name] == nil && i == 0 {
				names = append(names, r.Name)
			}
			all[i][r.Name] = append(all[i][r.Name], r)
		}
	}
	add(0, load)
	add(1, sload)
	for i := range rounds {
		fmt.Fprintf(os.Stderr, "round %d of %d, about 15 seconds\n", i+1, rounds)
		add(i%2, [2]side{a, s}[i%2].round(i))
		add(1-i%2, [2]side{a, s}[1-i%2].round(i))
	}
	fmt.Printf("\n%-46s %22s %22s\n", "", "AUREX", "SQLite")
	for _, n := range names {
		x, y := all[0][n], all[1][n]
		if len(y) == 0 {
			log.Fatalf("SQLite did not run %q", n)
		}
		for i := range x {
			if x[i].Rows != y[i].Rows {
				log.Fatalf("%s: AUREX found %d rows and SQLite %d", n, x[i].Rows, y[i].Rows)
			}
		}
		fmt.Printf("%-46s %22s %22s\n", n, show(x), show(y))
	}
	fmt.Printf("%-46s %22s %22s\n", "Python's own cost per call, included in SQLite", "", show(all[1]["overhead"]))
	sizes := func(when string) {
		fmt.Printf("%-46s %19.1f MB %19.1f MB\n", "Size on disk, "+when, size(filepath.Join(dir, "aurex")), size(filepath.Join(dir, "sqlite")))
	}
	sizes("in use, with logs")
	a.s.Close()
	check(a.db.Close())
	check(s.close())
	sizes("closed")
	_, _, err = aurex.Compact(filepath.Join(dir, "aurex"), aurex.Options{})
	check(err)
	files, err := filepath.Glob(filepath.Join(dir, "sqlite", "*"))
	check(err)
	if len(files) != 1 {
		log.Fatal("expected one SQLite file, once closed: ", files)
	}
	check(exec.Command("python3", "-c", "import sqlite3, sys; sqlite3.connect(sys.argv[1]).execute('VACUUM')", files[0]).Run())
	sizes("after compact and VACUUM")
	fmt.Println("\nTimes are the median, then the 99th percentile; middle of", rounds, "rounds.")
}

func show(rs []result) string {
	if len(rs) == 0 {
		return ""
	}
	mid := func(f func(result) float64) float64 {
		var v []float64
		for _, r := range rs {
			v = append(v, f(r))
		}
		slices.Sort(v)
		return v[len(v)/2]
	}
	if rs[0].Rate > 0 {
		return fmt.Sprintf("%.0f /s", mid(func(r result) float64 { return r.Rate }))
	}
	return fmt.Sprintf("%.3f (%.3f) ms", mid(func(r result) float64 { return r.Median }), mid(func(r result) float64 { return r.P99 }))
}

func size(dir string) float64 {
	var n int64
	check(filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		i, err := d.Info()
		if err == nil {
			n += i.Size()
		}
		return err
	}))
	return float64(n) / 1e6
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

// pick gives the same varied sequence in both languages.
func pick(i, n int) int { return i * 7919 % n }

type aurexSide struct {
	db      *aurex.DB
	s       *aurex.Session
	next    int
	updates int
}

func run(s *aurex.Session, q string) int {
	rs, err := s.Exec(q)
	if err != nil {
		log.Fatalf("%.200s\n%v", q, err)
	}
	return len(rs[len(rs)-1].Rows)
}

func newAurex(dir string) (*aurexSide, []result) {
	db, err := aurex.Open(dir, aurex.Options{})
	check(err)
	s, err := db.Session("user", false)
	check(err)
	a := &aurexSide{db: db, s: s, next: orders}
	run(s, `CREATE COLLECTION customers WITH SCHEMA { id: INT PRIMARY KEY, name: TEXT };
		CREATE COLLECTION orders WITH SCHEMA { id: INT PRIMARY KEY, customer: INT REFERENCES customers, ref: TEXT, total: INT };
		CREATE UNIQUE INDEX byname ON customers (name); CREATE INDEX byref ON orders (ref)`)
	batch := func(n int, line func(i int) string) float64 {
		start := time.Now()
		for i := 0; i < n; i += 1000 {
			var b strings.Builder
			b.WriteString("BEGIN;")
			for j := i; j < min(n, i+1000); j++ {
				b.WriteString(line(j))
			}
			run(s, b.String()+"COMMIT")
		}
		return float64(n) / time.Since(start).Seconds()
	}
	batch(customers, func(i int) string { return fmt.Sprintf(`INSERT INTO customers {id: %d, name: "c%d"};`, i, i) })
	rate := batch(orders, func(i int) string { return order(i) + ";" })
	know := batch(claims, func(i int) string {
		return fmt.Sprintf(`REMEMBER s%d.a%d = "value number w%d in group g%d";`, i/10, i%10, i, i%100)
	})
	batch(relations, func(i int) string {
		return fmt.Sprintf(`CONNECT n%d TO n%d AS r;`, pick(i, nodes), (i*104729+i/nodes)%nodes)
	})
	return a, []result{{Name: "Load 20,000 orders, 1,000 per transaction", Rate: rate}, {Name: "Load 10,000 claims, 1,000 per transaction", Rate: know}}
}

func order(i int) string {
	return fmt.Sprintf(`INSERT INTO orders {id: %d, customer: %d, ref: "r%d", total: %d}`, i, i%customers, i%customers, i%997)
}

func measure(name string, ask func(i int) int) result {
	var times []float64
	rows := 0
	for i, start := 0, time.Now(); i < 20 || time.Since(start) < each; i++ {
		t := time.Now()
		n := ask(i)
		times = append(times, float64(time.Since(t).Nanoseconds())/1e6)
		if i < 20 {
			rows += n
		}
	}
	slices.Sort(times)
	return result{Name: name, Median: times[len(times)/2], P99: times[len(times)*99/100], Rows: rows}
}

func (a *aurexSide) round(round int) []result {
	q := func(name, format string, arg func(i int) int) result {
		return measure(name, func(i int) int { return run(a.s, fmt.Sprintf(format, arg(i))) })
	}
	out := []result{
		q("Find an order by primary key", `FIND RECORDS IN orders WHERE id = %d`, func(i int) int { return pick(i, orders) }),
		q("Find 10 orders by an indexed field", `FIND RECORDS IN orders WHERE ref = "r%d" AND id < 20000`, func(i int) int { return pick(i, customers) }),
		q("Join: 10 orders by customer name", `FIND id, customer.name IN orders WHERE customer.name = "c%d" AND id < 20000`, func(i int) int { return pick(i, customers) }),
		q("Search 20,000 orders without an index", `FIND RECORDS IN orders WHERE total = %d AND id < 20000`, func(i int) int { return pick(i, 997) }),
		q("Total of 20,000 orders", `FIND SUM(total) IN orders WHERE id < %d`, func(int) int { return orders }),
		q("Join 20,000 orders with customers, total by name", `SELECT c.name, SUM(o.total) FROM orders o JOIN customers c ON c.id = o.customer WHERE o.id < %d GROUP BY c.name`, func(int) int { return orders }),
		q("Count and total for each of 2,000 customers", `FIND customer, COUNT(*), SUM(total) IN orders WHERE id < %d GROUP BY customer`, func(int) int { return orders }),
		q("Follow relations 3 deep", `TRACE FROM n%d DEPTH 3`, func(i int) int { return pick(i, nodes) }),
		q("Text search, 1 match", `RECALL * MATCHING "w%d" LIMIT 10`, func(i int) int { return pick(i, claims) }),
		q("Text search, best 10 of 100 matches", `RECALL * MATCHING "g%d" LIMIT 10`, func(i int) int { return pick(i, 100) }),
		measure("Insert one order, synced to disk", func(int) int { a.next++; run(a.s, order(a.next)); return 0 }),
		// Orders that exist, and a new value each time, so that every update writes.
		measure("Update one order, synced to disk", func(i int) int {
			a.updates++
			run(a.s, fmt.Sprintf(`UPDATE orders SET total = %d WHERE id = %d`, 5000+a.updates, orders+1+i%20))
			return 0
		}),
	}
	var wg sync.WaitGroup
	const per = 20
	start := time.Now()
	for w := range writers {
		s, err := a.db.Session("user", false)
		check(err)
		first := a.next + 1 + w*per
		wg.Go(func() {
			for i := range per {
				run(s, order(first+i))
			}
		})
	}
	wg.Wait()
	a.next += writers * per
	return append(out, result{Name: "50 writers at once, each insert synced", Rate: writers * per / time.Since(start).Seconds()})
}

type sqliteSide struct {
	in    *json.Encoder
	out   *bufio.Reader
	close func() error
}

func newSQLite(dir string) (*sqliteSide, []result) {
	c := exec.Command("python3", "perf/sqlite/sqlite.py", dir)
	c.Stderr = os.Stderr
	in, err := c.StdinPipe()
	check(err)
	out, err := c.StdoutPipe()
	check(err)
	check(c.Start())
	s := &sqliteSide{json.NewEncoder(in), bufio.NewReader(out), func() error { return errors.Join(in.Close(), c.Wait()) }}
	return s, s.read()
}

func (s *sqliteSide) read() (rs []result) {
	line, err := s.out.ReadBytes('\n')
	check(err)
	check(json.Unmarshal(line, &rs))
	return rs
}

func (s *sqliteSide) round(i int) []result {
	check(s.in.Encode(i))
	return s.read()
}
