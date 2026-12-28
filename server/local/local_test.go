package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

func start(t *testing.T) (dir string, s *Server) {
	t.Helper()
	dir, err := os.MkdirTemp("", "ax") // t.TempDir can be too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	db, err := aurex.Open("/db", aurex.Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	if s, err = Listen(db, dir); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve() }()
	t.Cleanup(func() {
		if err := errors.Join(s.Close(), <-served, db.Close()); err != nil {
			t.Error(err)
		}
		if left, _ := os.ReadDir(dir); len(left) > 0 {
			t.Errorf("left behind: %v", left)
		}
		os.RemoveAll(dir)
	})
	return dir, s
}

func dial(t *testing.T, dir, agent string, locked bool) *Client {
	t.Helper()
	k, err := Dial(dir, agent, locked)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k.Close)
	return k
}

func do(t *testing.T, k *Client, aql string) string {
	t.Helper()
	rs, err := k.Exec(aql)
	if err != nil {
		t.Fatalf("%s: %v", aql, err)
	}
	out := ""
	for _, r := range rs {
		out += fmt.Sprintln(r.Rows, r.Message)
	}
	return out
}

func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got error %v, want %q", err, want)
	}
}

func TestClientsShareADatabase(t *testing.T) {
	dir, _ := start(t)
	if st, err := os.Stat(Path(dir)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("socket permissions: %v, %v", st.Mode(), err)
	}
	a := dial(t, dir, "user", false)
	do(t, a, `REGISTER AGENT bot SANDBOXED; REMEMBER x.big = 9007199254740993`)
	b := dial(t, dir, "bot", true)
	if out := do(t, b, `RECALL x`); !strings.Contains(out, "9007199254740993") {
		t.Fatalf("got %s", out)
	}
	_, err := b.Exec(`REMEMBER x.y = 1`)
	wantErr(t, err, "sandboxed")
	_, err = b.Exec(`USE AGENT user`)
	wantErr(t, err, "")
	do(t, b, `BRANCH idea; REMEMBER x.y = 1`)
	if b.Agent() != "bot" || b.Branch() != "idea" || a.Branch() != "main" {
		t.Fatalf("bot is %s on %s, user on %s", b.Agent(), b.Branch(), a.Branch())
	}
	_, err = Dial(dir, "stranger", true)
	wantErr(t, err, "stranger")
	// Statements before a failing one are reported.
	rs, err := a.Exec(`REMEMBER p.q = 1; REVISE k999 TO 2`)
	wantErr(t, err, "k999")
	if len(rs) != 1 {
		t.Fatalf("%d results, want 1", len(rs))
	}
}

func TestParametersReachTheServer(t *testing.T) {
	dir, _ := start(t)
	k := dial(t, dir, "user", false)
	do(t, k, `CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, name: TEXT, f: FLOAT, b: BOOL}`)
	if _, err := k.Exec(`INSERT INTO c {id: $1, name: $2, f: $3, b: $4}`, int64(1<<62+1), `"; HELP`, 2.0, true); err != nil {
		t.Fatal(err)
	}
	rs, err := k.Exec(`FIND id IN c WHERE name = $n AND f = $f AND b = TRUE`, map[string]any{"n": `"; HELP`, "f": 2.0})
	if err != nil || len(rs) != 1 || len(rs[0].Rows) != 1 || fmt.Sprint(rs[0].Rows[0][0]) != "4611686018427387905" {
		t.Fatal(rs, err)
	}
	_, err = k.Exec(`WHY $1`)
	wantErr(t, err, "no value was given for $1")
	_, err = k.Exec(`WHY $1`, struct{}{})
	wantErr(t, err, "cannot use")
}

func TestManyClients(t *testing.T) {
	dir, _ := start(t)
	var wg sync.WaitGroup
	for g := range 20 {
		k := dial(t, dir, "user", false)
		wg.Go(func() {
			for i := range 10 {
				if _, err := k.Exec(fmt.Sprintf(`REMEMBER g%d.n HAS %d; RECALL g%d`, g, i, g)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if out := do(t, dial(t, dir, "user", false), `RECALL *; INSPECT DATABASE`); !strings.Contains(out, "200 claims") {
		t.Fatal(out[max(0, len(out)-300):])
	}
}

func TestAbandonedTransactionsEnd(t *testing.T) {
	dir, s := start(t)
	s.IdleTransaction = 100 * time.Millisecond
	a, b := dial(t, dir, "user", false), dial(t, dir, "user", false)
	do(t, a, `BEGIN; REMEMBER lost.a = 1`)
	if !a.InTransaction() {
		t.Fatal("not in a transaction")
	}
	if !a.last.Blocking {
		t.Error("BEGIN is not said to make others wait")
	}
	do(t, b, `REMEMBER kept.b = 1`) // waits for the first to time out
	_, err := a.Exec(`REMEMBER lost.c = 1; COMMIT`)
	wantErr(t, err, "rolled back")
	if a.InTransaction() {
		t.Fatal("still in a transaction")
	}
	do(t, a, `REMEMBER kept.d = 1`) // usable again
	do(t, a, `BEGIN CONCURRENT; REMEMBER kept.g = 1`)
	if !a.last.InTransaction || a.last.Blocking {
		t.Error("BEGIN CONCURRENT is said to make others wait, or not to be a transaction")
	}
	time.Sleep(3 * s.IdleTransaction) // nobody waits for this one, so it may take longer
	do(t, a, `COMMIT`)

	s.IdleTransaction = time.Hour
	c := dial(t, dir, "user", false)
	do(t, c, `BEGIN; REMEMBER lost.e = 1`)
	c.Close() // disconnecting rolls back at once
	do(t, b, `REMEMBER kept.f = 1`)
	if out := do(t, b, `RECALL *`); strings.Contains(out, "lost") || !strings.Contains(out, "4 claims") {
		t.Fatal(out)
	}
}

func TestShutdown(t *testing.T) {
	dir, s := start(t)
	a, b := dial(t, dir, "user", false), dial(t, dir, "user", false)
	do(t, a, `BEGIN; REMEMBER x.y = 1`)
	blocked := make(chan error)
	go func() { _, err := b.Exec(`REMEMBER x.z = 1`); blocked <- err }()
	time.Sleep(50 * time.Millisecond)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// If a is disconnected first, b may finish its write and hear so before its turn.
	err := <-blocked
	if err == nil {
		_, err = b.Exec(`RECALL *`)
	}
	wantErr(t, err, "may or may not have been saved")
	_, err = b.Exec(`RECALL *`)
	wantErr(t, err, "lost earlier")
	if _, err := Dial(dir, "user", false); !errors.Is(err, ErrNoServer) {
		t.Fatalf("got %v", err)
	}
}

func TestSocketLeftBehind(t *testing.T) {
	dir, s := start(t)
	other := filepath.Join(dir, "db2")
	os.Mkdir(other, 0o700)
	defer os.RemoveAll(other)
	dead, err := Listen(s.db, other)
	if err != nil {
		t.Fatal(err)
	}
	dead.l.Close() // as if killed: the file stays
	if _, err := Dial(other, "user", false); !errors.Is(err, ErrNoServer) {
		t.Fatalf("got %v", err)
	}
	again, err := Listen(s.db, other)
	if err != nil {
		t.Fatal(err)
	}
	go again.Serve()
	dial(t, other, "user", false)
	again.Close()
	_, err = Listen(s.db, "/"+strings.Repeat("x", 200))
	wantErr(t, err, "too long")
}

func TestStop(t *testing.T) {
	dir, _ := start(t)
	k := dial(t, dir, "user", false)
	do(t, k, `CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, n: INT}`)
	k.c.Write([]byte("{\"Stop\":true}\n")) // nothing is running, so this does nothing
	var rows []string
	for i := range 2000 {
		rows = append(rows, fmt.Sprintf("{id: %d, n: 1}", i))
	}
	do(t, k, `INSERT INTO c `+strings.Join(rows, ", "))
	// The request may take a while to send, and stopping before it arrives does nothing.
	finished := make(chan struct{})
	var asking sync.WaitGroup
	asking.Go(func() {
		for {
			select {
			case <-finished:
				return
			case <-time.After(100 * time.Millisecond):
				k.c.Write([]byte("{\"Stop\":true}\n"))
			}
		}
	})
	begun := time.Now()
	// Many seconds of work.
	_, err := k.Exec(strings.Repeat("FIND COUNT(*) IN c WHERE n = 2;", 50_000))
	close(finished)
	asking.Wait()
	wantErr(t, err, "stopped")
	if d := time.Since(begun); d > 20*time.Second {
		t.Errorf("took %v to stop", d)
	}
	if out := do(t, k, `FIND COUNT(*) IN c`); !strings.Contains(out, "2000") {
		t.Errorf("after stopping, got %s", out)
	}
	// Text that merely mentions it is not a request to stop.
	if out := do(t, k, `REMEMBER a.b = """Stop"":true"`); !strings.Contains(out, "Stop") {
		t.Error(out)
	}
}
