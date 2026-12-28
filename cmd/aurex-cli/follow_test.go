package main

import (
	"bytes"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/server/local"
)

// output is what a command has written so far.
type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(b []byte) (int, error) { o.mu.Lock(); defer o.mu.Unlock(); return o.b.Write(b) }

func (o *output) wait(t *testing.T, want string, times int) {
	t.Helper()
	for range 3000 {
		o.mu.Lock()
		text := o.b.String()
		o.mu.Unlock()
		if strings.Count(text, want) >= times {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %q in: %s", want, o.b.String())
}

func background(t *testing.T, args ...string) (*osexec.Cmd, *output) {
	t.Helper()
	cmd, out := command(args...), &output{}
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait() })
	return cmd, out
}

func run(t *testing.T, db, text string) string {
	t.Helper()
	out, err := command("-db", db, "-c", text).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", text, err, out)
	}
	return string(out)
}

func TestFollowAndPromote(t *testing.T) {
	db := folder(t)
	to := filepath.Join(filepath.Dir(db), "copy")
	if out, err := command("-db", db, "follow", to).CombinedOutput(); err == nil {
		t.Fatalf("followed nothing: %s", out)
	}
	run(t, db, `REMEMBER a.b = 1`)
	if out, err := command("-db", db, "follow", db).CombinedOutput(); err == nil || !strings.Contains(string(out), "itself") {
		t.Fatalf("%v: %s", err, out)
	}
	server, serving := background(t, "-db", db, "serve")
	serving.wait(t, "serving", 1)
	follower, said := background(t, "-db", db, "follow", to)
	said.wait(t, "up to date", 1)
	for range 500 { // the socket may take a moment
		if _, err := os.Stat(local.Path(to)); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if out := run(t, to, "RECALL a; INSPECT COPIES"); !strings.Contains(out, "a.b") || !strings.Contains(out, "following") {
		t.Fatal(out)
	}
	if out, err := command("-db", to, "-c", "REMEMBER a.x = 1").CombinedOutput(); err == nil || !strings.Contains(string(out), "only be read") {
		t.Fatalf("changed a copy that follows: %v: %s", err, out)
	}
	if out, err := command("-db", to, "follow", to+"2").CombinedOutput(); err == nil || !strings.Contains(string(out), "itself a copy") {
		t.Fatalf("followed a copy: %v: %s", err, out)
	}
	if out, err := command("-db", to, "promote").CombinedOutput(); err == nil {
		t.Fatalf("promoted a copy that is being written: %s", out)
	}
	run(t, db, `REMEMBER a.c = 2`)
	until := func() {
		for !strings.Contains(run(t, db, `INSPECT COPIES`), "up to date") {
			time.Sleep(10 * time.Millisecond)
		}
	}
	until()

	// The server is killed, and comes back with something new.
	server.Process.Kill()
	server.Wait()
	said.wait(t, "trying to connect again", 1)
	if out := run(t, to, "RECALL a; INSPECT COPIES"); !strings.Contains(out, "a.c") || !strings.Contains(out, "not connected") {
		t.Fatal(out)
	}
	run(t, db, `REMEMBER a.d = 3`)
	_, serving = background(t, "-db", db, "serve")
	serving.wait(t, "serving", 1)
	said.wait(t, "up to date", 2)
	run(t, db, `REMEMBER a.e = 4`)
	until()
	follower.Process.Signal(syscall.SIGTERM)
	if err := follower.Wait(); err != nil {
		t.Fatal(err, said.b.String())
	}

	run(t, db, `REMEMBER a.f = 5`) // too late
	if out, err := command("-db", to, "promote").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if out := run(t, to, `INSPECT DATABASE; RECALL a`); strings.Count(out, "a.") != 4 && !strings.Contains(out, "4 claims") {
		t.Fatal(out)
	}
	if out, err := command("-db", db, "follow", to).CombinedOutput(); err == nil || !strings.Contains(string(out), "other than a copy") {
		t.Fatalf("would replace a database: %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(to, "COPY")); err == nil {
		t.Error("still marked as a copy")
	}
}

// The server is killed while many write. Whatever it had answered as saved is in the copy.
func TestNothingConfirmedIsLost(t *testing.T) {
	db := folder(t)
	to := filepath.Join(filepath.Dir(db), "copy")
	run(t, db, `CREATE COLLECTION t WITH SCHEMA {id: INT PRIMARY KEY}`)
	server, serving := background(t, "-db", db, "-copies", "1", "serve")
	serving.wait(t, "serving", 1)
	if out, err := command("-db", db, "-c", `INSERT INTO t {id: 1000000}`).CombinedOutput(); err == nil || !strings.Contains(string(out), "nothing was saved") {
		t.Fatalf("%v: %s", err, out)
	}
	follower, said := background(t, "-db", db, "follow", to)
	said.wait(t, "up to date", 1)
	for !strings.Contains(run(t, db, `INSPECT COPIES`), "up to date") {
		time.Sleep(10 * time.Millisecond)
	}
	var mu sync.Mutex
	var saved []int
	var wg sync.WaitGroup
	for w := range 8 {
		k, err := local.Dial(db, "user", false)
		if err != nil {
			t.Fatal(err)
		}
		defer k.Close()
		wg.Go(func() {
			for n := w; ; n += 8 {
				if _, err := k.Exec(`INSERT INTO t {id: $1}`, n); err != nil {
					return
				}
				mu.Lock()
				saved = append(saved, n)
				mu.Unlock()
			}
		})
	}
	time.Sleep(700 * time.Millisecond)
	server.Process.Kill()
	server.Wait()
	wg.Wait()
	follower.Process.Signal(syscall.SIGTERM)
	follower.Wait()
	os.Remove(local.Path(db)) // left by the server that was killed
	if out, err := command("-db", to, "promote").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	d, err := aurex.Open(to, aurex.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s, err := d.Session("user", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) < 20 {
		t.Errorf("only %d were saved", len(saved))
	}
	for _, id := range saved {
		if rs, err := s.Exec(`FIND RECORDS IN t WHERE id = $1`, id); err != nil || len(rs[0].Rows) != 1 {
			t.Fatalf("%d of %d was answered as saved and is lost: %v", id, len(saved), err)
		}
	}
	t.Logf("%d saved before the end", len(saved))
}
