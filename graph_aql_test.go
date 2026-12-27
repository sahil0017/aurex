package aurex

import (
	"fmt"
	"testing"
)

func TestAQLGraphCommandsAndTransactions(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s, err := db.Session("user", false)
	if err != nil {
		t.Fatalf("session: %v", err)
	}

	// Build a relation graph using AQL (including block comments).
	_, err = s.Exec(`
		/* Establish service dependency topology */
		CONNECT acme TO cloud-db AS USES WEIGHT 0.95 WITH { env: "prod" };
		CONNECT cloud-db TO raft-cluster AS RUNS_ON WEIGHT 0.9;
		CONNECT raft-cluster TO nvme-pool AS STORES_ON WEIGHT 1.0;
		CONNECT acme TO analytics AS USES WEIGHT 0.4;
	`)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	// Test ACID rollback of CONNECT.
	_, err = s.Exec(`
		BEGIN;
		CONNECT temp-a TO temp-b AS TEMP;
		ROLLBACK;
	`)
	if err != nil {
		t.Fatalf("rollback tx: %v", err)
	}

	// INSPECT GRAPH should have 4 edges (not 5).
	res, err := s.Exec(`INSPECT GRAPH`)
	if err != nil {
		t.Fatalf("inspect graph: %v", err)
	}
	if res[0].Message != "4 edges" {
		t.Fatalf("expected 4 edges, got %q", res[0].Message)
	}

	// TRACE with MIN WEIGHT filter skips analytics (0.4).
	res, err = s.Exec(`TRACE FROM acme OUTGOING DEPTH 3 MIN WEIGHT 0.8`)
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if len(res[0].Rows) != 3 {
		t.Fatalf("expected 3 traced entities, got %d: %+v", len(res[0].Rows), res[0].Rows)
	}

	// PATH (bidirectional BFS) from acme to nvme-pool -> 3 hops.
	res, err = s.Exec(`PATH FROM acme TO nvme-pool`)
	if err != nil {
		t.Fatalf("path: %v", err)
	}
	if len(res[0].Rows) != 3 || res[0].Rows[0][2] != "USES" || res[0].Rows[2][3] != "nvme-pool" {
		t.Fatalf("unexpected path rows: %+v", res[0].Rows)
	}

	// DISCONNECT and verify persistence across Close/Open.
	if _, err := s.Exec(`DISCONNECT acme FROM analytics AS USES`); err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	db, err = Open(dir, Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db.Close()
	s, err = db.Session("user", false)
	if err != nil {
		t.Fatalf("reopen session: %v", err)
	}
	res, err = s.Exec(`INSPECT GRAPH`)
	if err != nil || res[0].Message != "3 edges" {
		t.Fatalf("after reopen: err=%v msg=%q", err, res[0].Message)
	}
}

func TestAQLRichPredicatesAndOffset(t *testing.T) {
	db, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	s, err := db.Session("user", false)
	if err != nil {
		t.Fatalf("session: %v", err)
	}

	_, err = s.Exec(`
		CREATE COLLECTION orders WITH SCHEMA {
			id: INT PRIMARY KEY,
			customer: TEXT NOT NULL,
			status: TEXT NOT NULL,
			amount: INT NOT NULL
		};
		INSERT INTO orders
			{ id: 1, customer: "Acme Corp", status: "paid", amount: 100 },
			{ id: 2, customer: "Acme Labs", status: "pending", amount: 250 },
			{ id: 3, customer: "Beta Inc", status: "paid", amount: 400 },
			{ id: 4, customer: "Gamma Corp", status: "cancelled", amount: 500 },
			{ id: 5, customer: "Delta Corp", status: "paid", amount: 300 };
	`)
	if err != nil {
		t.Fatalf("setup: %v", err)
	}

	// IN + BETWEEN + ORDER BY + LIMIT + OFFSET.
	res, err := s.Exec(`
		FIND id, customer IN orders
		WHERE status IN ("paid", "pending") AND amount BETWEEN 100 AND 350
		ORDER BY amount ASC
		LIMIT 1 OFFSET 1
	`)
	if err != nil {
		t.Fatalf("find IN/BETWEEN/OFFSET: %v", err)
	}
	if len(res[0].Rows) != 1 || res[0].Rows[0][0] != int64(2) {
		t.Fatalf("expected id=2 (amount 250), got %+v", res[0].Rows)
	}

	// NOT IN + ENDS WITH.
	res, err = s.Exec(`
		FIND id IN orders
		WHERE status NOT IN ("cancelled") AND customer ENDS WITH "Corp"
		ORDER BY id ASC
	`)
	if err != nil {
		t.Fatalf("find NOT IN/ENDS WITH: %v", err)
	}
	if len(res[0].Rows) != 2 || res[0].Rows[0][0] != int64(1) || res[0].Rows[1][0] != int64(5) {
		t.Fatalf("expected ids [1, 5], got %+v", res[0].Rows)
	}

	// STARTS WITH.
	res, err = s.Exec(`FIND id IN orders WHERE customer STARTS WITH "acme" ORDER BY id ASC`)
	if err != nil {
		t.Fatalf("find STARTS WITH: %v", err)
	}
	if len(res[0].Rows) != 2 || res[0].Rows[0][0] != int64(1) || res[0].Rows[1][0] != int64(2) {
		t.Fatalf("expected ids [1, 2], got %+v", res[0].Rows)
	}
}

func TestInspectEntities(t *testing.T) {
	db, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := db.Session("user", false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	res, err := s.Exec(`INSPECT ENTITIES; CONNECT a TO hub AS r; CONNECT b TO hub AS r;
		CONNECT hub TO c AS r; CONNECT hub TO c AS other; CONNECT d TO d AS self; INSPECT ENTITIES`)
	if err != nil {
		t.Fatal(err)
	}
	if first := res[0]; first.Message != "0 entities" || len(first.Rows) != 0 {
		t.Errorf("empty graph: %q %v", first.Message, first.Rows)
	}
	last := res[len(res)-1]
	want := "[[hub 2 2] [c 0 2] [d 1 1] [a 1 0] [b 1 0]]"
	if got := fmt.Sprint(last.Rows); got != want || last.Message != "5 entities" {
		t.Errorf("got %q %s, want %s", last.Message, got, want)
	}
	if _, err := s.Exec(`CONNECT e TO f AS r; DISCONNECT e FROM f AS r`); err != nil {
		t.Fatal(err)
	}
	if res, err = s.Exec(`INSPECT ENTITIES`); err != nil || len(res[0].Rows) != 5 {
		t.Errorf("after disconnecting: %v %v", res, err)
	}
}

// A relation keeps its own direction, whichever way it was followed.
func TestTraceShowsBothEnds(t *testing.T) {
	db, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := db.Session("user", false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	res, err := s.Exec(`CONNECT a TO b AS r; CONNECT b TO c AS r; TRACE FROM c INCOMING; TRACE FROM b BOTH`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(res[2].Rows), "[[1 b r b c 1] [2 a r a b 1]]"; got != want {
		t.Errorf("incoming: got %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(res[3].Rows), "[[1 c r b c 1] [1 a r a b 1]]"; got != want {
		t.Errorf("both: got %s, want %s", got, want)
	}
}
