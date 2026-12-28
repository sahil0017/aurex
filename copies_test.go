package aurex

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

// A change that was saved but not confirmed is an error, and still counts as made.
func TestUnconfirmed(t *testing.T) {
	db, err := Open("/db", Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := db.Session("user", false)
	if err != nil {
		t.Fatal(err)
	}
	db.RequireCopies(1, 100*time.Millisecond)
	if _, err := s.Exec(`REMEMBER a.b = 1`); !errors.Is(err, engine.ErrFewCopies) {
		t.Fatal(err)
	}
	if _, err := s.Exec(`BEGIN; BRANCH b; COMMIT`); !errors.Is(err, engine.ErrFewCopies) || s.Branch() != "main" || s.InTransaction() {
		t.Fatal(err, s.Branch())
	}
	// A copy that hangs after its first batch.
	a, b := net.Pipe()
	fed := make(chan struct{})
	go func() { db.Feed(a, a, "test", nil); a.Close(); close(fed) }()
	c, err := engine.OpenCopy("/copy", engine.Options{FS: vfs.NewMem()})
	if err != nil {
		t.Fatal(err)
	}
	joined, hang, ended := make(chan bool, 1), make(chan bool), make(chan bool)
	go func() {
		c.Follow(b, b, func(engine.Batch) {
			select {
			case joined <- true:
			default:
			}
			<-hang
		})
		close(ended)
	}()
	<-joined
	for i, q := range []string{`BRANCH b1`, `BEGIN; BRANCH b2; COMMIT`, `BEGIN CONCURRENT; BRANCH b3; COMMIT`} {
		want := []string{"b1", "b2", "b3"}[i]
		var rs []*Result
		for { // until its first answer has arrived
			if rs, err = s.Exec(q); !errors.Is(err, engine.ErrFewCopies) {
				break
			}
		}
		if !errors.Is(err, engine.ErrUnconfirmed) || s.Branch() != want || s.InTransaction() || len(rs) == 0 {
			t.Errorf("%s: %v, on %s, results %v", q, err, s.Branch(), rs)
		}
	}
	rs, err := s.Exec(`INSPECT BRANCHES`)
	if err != nil || len(rs[0].Rows) != 4 {
		t.Error(err, rs)
	}
	b.Close()
	close(hang)
	<-ended
	<-fed
	s.Close()
	if err := errors.Join(c.Close(), db.Close()); err != nil {
		t.Fatal(err)
	}
}
