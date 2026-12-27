package aurex

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

func TestStoppedStatementsChangeNothing(t *testing.T) {
	db, err := Open("/db", Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := db.Session("user", false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	must := func(q string) []*Result {
		t.Helper()
		rs, err := s.Exec(q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return rs
	}
	must(`CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY}; INSERT INTO c {id: 1}`)
	ctx, stop := context.WithCancel(context.Background())
	if _, err := s.ExecContext(ctx, `FIND id IN c`); err != nil {
		t.Fatal(err)
	}
	must(`BEGIN; INSERT INTO c {id: 2}`)
	stop()
	for _, q := range []string{`COMMIT`, `FIND id IN c`, `INSERT INTO c {id: 3}`, `RECALL *`} {
		if _, err := s.ExecContext(ctx, q); !errors.Is(err, engine.ErrStopped) {
			t.Errorf("%s: got %v", q, err)
		}
	}
	if s.InTransaction() {
		t.Error("the transaction is still open")
	}
	if rs := must(`FIND id IN c`); len(rs[0].Rows) != 1 {
		t.Errorf("got %v, want only record 1", rs[0].Rows)
	}

	// Matching in memory notices too, although it reads no pages.
	must(`BEGIN`)
	for i := range 3000 {
		must(fmt.Sprintf(`INSERT INTO c {id: %d}`, 10+i))
	}
	must(`COMMIT`)
	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.ExecContext(short, `FIND COUNT(*) IN c AS a JOIN c AS b ON a.id != b.id JOIN c AS d ON d.id != a.id`); !errors.Is(err, engine.ErrStopped) || time.Since(start) > 5*time.Second {
		t.Errorf("a long join: got %v after %v", err, time.Since(start))
	}

	// Reading stops part way, and what follows in the same transaction can still be saved.
	err = db.eng.Update(func(tx *engine.Tx) error {
		tx.Stop = ctx.Done()
		if _, err := tx.Collections(); !errors.Is(err, engine.ErrStopped) {
			t.Errorf("reading pages: got %v", err)
		}
		tx.Stop = nil
		_, err := tx.Collections()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
