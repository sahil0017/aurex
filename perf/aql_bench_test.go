package perf

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sahil0017/aurex"
)

func BenchmarkAQLFindFiltered(b *testing.B) {
	db, err := aurex.Open(b.TempDir(), aurex.Options{})
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	s, err := db.Session("user", false)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := s.Exec(`
		CREATE COLLECTION orders WITH SCHEMA {
			id: INT PRIMARY KEY,
			customer: TEXT NOT NULL,
			status: TEXT NOT NULL,
			amount: INT NOT NULL
		};
	`); err != nil {
		b.Fatal(err)
	}
	var sb strings.Builder
	sb.WriteString("INSERT INTO orders ")
	for i := range 2000 {
		if i > 0 {
			sb.WriteString(",")
		}
		status := "paid"
		if i%3 == 0 {
			status = "pending"
		}
		fmt.Fprintf(&sb, `{ id: %d, customer: "Acme-%d", status: %q, amount: %d }`, i+1, i%50, status, 100+(i%500))
	}
	if _, err := s.Exec(sb.String()); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for b.Loop() {
		if _, err := s.Exec(`FIND id, amount IN orders WHERE status IN ("paid") AND amount BETWEEN 200 AND 300 ORDER BY amount DESC LIMIT 10 OFFSET 5`); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAQLGraphPath(b *testing.B) {
	db, err := aurex.Open(b.TempDir(), aurex.Options{})
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	s, err := db.Session("user", false)
	if err != nil {
		b.Fatal(err)
	}
	var sb strings.Builder
	for i := range 500 {
		fmt.Fprintf(&sb, "CONNECT n%04d TO n%04d AS NEXT;\n", i, (i+1)%500)
		fmt.Fprintf(&sb, "CONNECT n%04d TO n%04d AS JUMP;\n", i, (i+25)%500)
	}
	if _, err := s.Exec(sb.String()); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for b.Loop() {
		if _, err := s.Exec(`PATH FROM n0000 TO n0125`); err != nil {
			b.Fatal(err)
		}
	}
}
