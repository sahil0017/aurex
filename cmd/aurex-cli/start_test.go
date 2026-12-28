package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/server/local"
)

// The test program acts as aurex-cli when it is run with this set.
const asCommand = "AUREX_TEST_COMMAND"

func TestMain(m *testing.M) {
	if os.Getenv(asCommand) != "" {
		main()
		return
	}
	os.Setenv(asCommand, "1")
	// With -race, each command would otherwise sleep for a second as it ends. A server that
	// "start" began would be gone, unused, before the client that asked for it could connect.
	os.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	os.Exit(m.Run())
}

func folder(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ax") // t.TempDir can be too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		gone(t, filepath.Join(dir, "db"))
		os.RemoveAll(dir)
	})
	return filepath.Join(dir, "db")
}

// gone waits until the server has stopped, and has closed the database after its socket.
func gone(t *testing.T, db string) {
	t.Helper()
	for range 1000 {
		if _, err := os.Stat(local.Path(db)); errors.Is(err, os.ErrNotExist) {
			l, err := vfs.OS{}.Lock(filepath.Join(db, "LOCK"))
			if err == nil {
				l.Close()
				return
			}
			if errors.Is(err, os.ErrNotExist) { // there never was a database
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the server did not stop")
}

func command(args ...string) *osexec.Cmd { return osexec.Command(os.Args[0], args...) }

type answer struct {
	Results []struct{ Rows [][]any }
	Error   string
}

func pipe(t *testing.T, db, requests string, args ...string) ([]answer, error) {
	t.Helper()
	cmd := command(append([]string{"-db", db, "-idle", "300ms"}, append(args, "pipe")...)...)
	cmd.Stdin = strings.NewReader(requests)
	out, err := cmd.Output()
	var as []answer
	for line := range bytes.Lines(out) {
		var a answer
		if err := json.Unmarshal(line, &a); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		as = append(as, a)
	}
	return as, err
}

func TestPipe(t *testing.T) {
	db := folder(t)
	as, err := pipe(t, db, `{"AQL":"REMEMBER a.b = $1","Args":{"1":"two\nlines"}}
{"AQL":"NONSENSE"}
{"AQL":"RECALL a; REGISTER AGENT bot SANDBOXED"}`) // the last without an end of line
	if err != nil || len(as) != 3 || as[0].Error != "" || as[1].Error == "" || len(as[2].Results) != 2 || len(as[2].Results[0].Rows) != 1 {
		t.Fatal(as, err)
	}
	as, err = pipe(t, db, `{"AQL":"REMEMBER a.c = 1"}`, "-agent", "bot")
	if err != nil || len(as) != 1 || !strings.Contains(as[0].Error, "sandboxed") {
		t.Fatal(as, err)
	}
	// An error before the first request is a reply too.
	as, err = pipe(t, db, "", "-agent", "stranger")
	if err == nil || len(as) != 1 || !strings.Contains(as[0].Error, "stranger") {
		t.Fatal(as, err)
	}
	as, err = pipe(t, "/dev/null/db", "")
	if err == nil || len(as) != 1 || !strings.Contains(as[0].Error, "could not start a server") {
		t.Fatal(as, err)
	}
}

func TestManyStartAtOnce(t *testing.T) {
	db := folder(t)
	const n = 12
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			as, err := pipe(t, db, fmt.Sprintf(`{"AQL":"REMEMBER s%d.n = 1"}`, i))
			if err != nil || len(as) != 1 || as[0].Error != "" {
				t.Error(as, err)
			}
		})
	}
	wg.Wait()
	as, err := pipe(t, db, `{"AQL":"RECALL *"}`)
	if err != nil || len(as) != 1 || len(as[0].Results[0].Rows) != n {
		t.Fatal(as, err)
	}
}

// Clients that come just as the server stops are served by the next one.
func TestStartWhileStopping(t *testing.T) {
	db := folder(t)
	for i := range 40 {
		cmd := command("-db", db, "-idle", "20ms", "pipe")
		cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"AQL":"REMEMBER s%d.n = 1"}`, i))
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "remembered") {
			t.Fatalf("%v: %s", err, out)
		}
		time.Sleep(time.Duration(10+i/2) * time.Millisecond)
	}
	as, err := pipe(t, db, `{"AQL":"RECALL *"}`)
	if err != nil || len(as[0].Results[0].Rows) != 40 {
		t.Fatal(as, err)
	}
}

func TestStartAfterACrash(t *testing.T) {
	db := folder(t)
	if as, err := pipe(t, db, `{"AQL":"REMEMBER a.b = 1"}`); err != nil {
		t.Fatal(as, err)
	}
	gone(t, db)
	server := command("-db", db, "serve")
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	for range 500 {
		if k, err := local.Dial(db, "user", false); err == nil {
			_, err = k.Exec(`REMEMBER a.c = 1`)
			k.Close()
			if err != nil {
				t.Error(err)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	server.Process.Kill()
	server.Wait()
	if _, err := os.Stat(local.Path(db)); err != nil {
		t.Fatal("the socket should have been left behind:", err)
	}
	as, err := pipe(t, db, `{"AQL":"RECALL *"}`)
	if err != nil || len(as) != 1 || len(as[0].Results[0].Rows) != 2 {
		t.Fatal(as, err)
	}
}

// The Python and Node clients start a server, share it, and say what is wrong if they cannot.
func TestClientsStartAServer(t *testing.T) {
	clients, err := filepath.Abs("../../clients")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ program, flag, code string }{
		{"python3", "-c", `
import os, sys, multiprocessing
sys.path.insert(0, sys.argv[2] + "/python")
sys.dont_write_bytecode = True
import aurex
def work(i):
    with aurex.connect(sys.argv[1]) as db:
        db.execute("REMEMBER p%d.n = $1" % i, i)
ps = [multiprocessing.get_context("fork").Process(target=work, args=(i,)) for i in range(4)]
[p.start() for p in ps]; [p.join() for p in ps]
with aurex.connect(sys.argv[1]) as db:
    assert len(db.rows("RECALL *")) == 4
for command, want in (("/no/such/command", "go install"), ("false", "")):
    os.environ["AUREX_CLI"] = command
    try: aurex.connect(sys.argv[1] + "2")
    except ConnectionError as e: assert want in str(e), e
    else: raise SystemExit("connected")
`},
		{"node", "--input-type=module", `
const [dir, clients] = process.argv.slice(-2);
const { connect } = await import(clients + "/node/aurex.mjs");
await Promise.all([0, 1, 2, 3].map(async (i) => {
  const db = await connect(dir);
  await db.execute("REMEMBER p" + i + ".n = $1", i);
  db.close();
}));
const db = await connect(dir);
if ((await db.rows("RECALL *")).length !== 4) throw new Error("rows");
db.close();
process.env.AUREX_CLI = "/no/such/command";
const said = await connect(dir + "2").then(() => "connected", (err) => err.message);
if (!said.includes("go install")) throw new Error(said);
`},
	} {
		t.Run(c.program, func(t *testing.T) {
			if _, err := osexec.LookPath(c.program); err != nil {
				t.Skip(err)
			}
			db := folder(t)
			// The clients have no setting for the time, so give it here.
			script := filepath.Join(filepath.Dir(db), "aurex-cli")
			if err := os.WriteFile(script, fmt.Appendf(nil, "#!/bin/sh\nexec '%s' -idle 2s \"$@\"\n", os.Args[0]), 0o700); err != nil {
				t.Fatal(err)
			}
			args := []string{c.flag, c.code, db, clients}
			if c.program == "node" {
				args = []string{c.flag, "-e", c.code, "--", db, clients}
			}
			cmd := osexec.Command(c.program, args...)
			cmd.Env = append(os.Environ(), "AUREX_CLI="+script)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}

// The Python and Node clients take an address, AUREX_URL, or the parts of an address.
func TestClientsLogIn(t *testing.T) {
	clients, err := filepath.Abs("../../clients")
	if err != nil {
		t.Fatal(err)
	}
	db := folder(t)
	as, err := pipe(t, db, `{"AQL":"REGISTER AGENT \"a b@c:d\"; REGISTER AGENT bot; CREATE TOKEN FOR \"a b@c:d\""}`)
	if err != nil || as[0].Error != "" {
		t.Fatal(as, err)
	}
	row := as[0].Results[2].Rows[0]
	gone(t, db)
	server := command("-db", db, "-listen", "127.0.0.1:0", "serve")
	said, err := server.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { server.Process.Signal(os.Interrupt); server.Wait() }()
	b := make([]byte, 200)
	n, err := said.Read(b)
	if err != nil {
		t.Fatal(err)
	}
	at, _, _ := strings.Cut(strings.TrimPrefix(string(b[:n]), "listening on "), ";")
	go io.Copy(io.Discard, said)
	address := strings.Replace(row[1].(string), "localhost:"+aurex.DefaultPort, at, 1)
	for _, c := range []struct{ program, flag, code string }{
		{"python3", "-c", `
import os, sys
sys.path.insert(0, sys.argv[1] + "/python")
sys.dont_write_bytecode = True
import aurex
url, token = os.environ["AUREX_URL"], sys.argv[2]
host, port = url.split("@")[1].split("?")[0].split(":")
part = dict(host=host, port=int(port), user="a b@c:d", token=token, cert=url.split("cert=")[1])
old = "aurex://" + token + "@" + url.split("@")[1]
for db in aurex.connect(), aurex.connect(url), aurex.connect(old), aurex.connect(**part):
    with db: db.execute("RECALL *")
try: aurex.connect(**{**part, "user": "bot"})
except aurex.AurexError as e: assert "login refused" in str(e), e
else: raise SystemExit("connected as another")
for bad in "aurex://bot:@" + url.split("@")[1], "aurex://" + url.split("@")[1]:
    try: aurex.connect(bad)
    except ValueError as e: assert "looks like" in str(e), e
    else: raise SystemExit("connected without a token")
`},
		{"node", "--input-type=module", `
const [clients, token] = process.argv.slice(-2);
const { connect } = await import(clients + "/node/aurex.mjs");
const url = process.env.AUREX_URL;
const rest = url.split("@")[1];
const [host, port] = rest.split("?")[0].split(":");
const part = { host, port: Number(port), user: "a b@c:d", token, cert: url.split("cert=")[1] };
for (const where of [undefined, url, "aurex://" + token + "@" + rest, part]) {
  const db = await connect(where);
  await db.execute("RECALL *");
  db.close();
}
for (const [where, want] of [[{ ...part, user: "bot" }, "login refused"], ["aurex://bot:@" + rest, "looks like"], ["aurex://" + rest, "looks like"]]) {
  const said = await connect(where).then(() => "connected", (err) => err.message);
  if (!said.includes(want)) throw new Error(said);
}
`},
	} {
		t.Run(c.program, func(t *testing.T) {
			if _, err := osexec.LookPath(c.program); err != nil {
				t.Skip(err)
			}
			args := []string{c.flag, c.code, clients, row[0].(string)}
			if c.program == "node" {
				args = []string{c.flag, "-e", c.code, "--", clients, row[0].(string)}
			}
			cmd := osexec.Command(c.program, args...)
			cmd.Env = append(os.Environ(), "AUREX_URL="+address)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}
