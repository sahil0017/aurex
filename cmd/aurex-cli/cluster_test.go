package main

import (
	"fmt"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sahil0017/aurex/server/local"
)

// Three real servers. The one that leads is killed, and the others go on with all that was
// saved. It comes back, and gets what it missed.
func TestCluster(t *testing.T) {
	db := folder(t)
	var hosts, dirs []string
	for i := range 3 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close() // all at once, so that they differ
		hosts = append(hosts, l.Addr().String())
		dirs = append(dirs, db+strings.Repeat("x", i))
		if i > 0 {
			d := dirs[i]
			t.Cleanup(func() { gone(t, d) })
		}
		l.Close()
	}
	refused := func(want string, args ...string) {
		t.Helper()
		if out, err := command(args...).CombinedOutput(); err == nil || !strings.Contains(string(out), want) {
			t.Fatalf("%v: got %v %s, want %q", args, err, out, want)
		}
	}
	all := strings.Join(hosts, ",")
	refused("no such file", "-db", db, "cluster", all)
	run(t, db, `CREATE COLLECTION t WITH SCHEMA {id: INT PRIMARY KEY}`)
	token := regexp.MustCompile(`aurex://user:[^@]*@`).FindString(run(t, db, `CREATE TOKEN FOR user`))
	refused("at least three", "-db", db, "cluster", hosts[0]+","+hosts[1])
	refused("twice", "-db", db, "cluster", hosts[0]+","+hosts[1]+","+hosts[1])
	out, err := command("-db", db, "cluster", all).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	join := regexp.MustCompile(`aurex://cluster:[^']*`).FindAllString(string(out), -1)
	if len(join) != 2 || token == "" {
		t.Fatalf("%q %s", token, out)
	}
	refused("already", "-db", db, "cluster", all)
	refused("belongs to a cluster", "-db", db, "-c", "RECALL *")
	refused("belongs to a cluster", "-db", db, "start")
	refused("belongs to a cluster", "-db", db, "pipe")
	refused("belongs to a cluster", "-db", db, "compact")
	refused("-copies", "-db", db, "-copies", "1", "serve")
	refused("not empty", "-db", db, "join", join[0])
	cert := join[0][strings.Index(join[0], "?"):]
	for i, j := range join {
		if out, err := command("-db", dirs[i+1], "join", j).CombinedOutput(); err != nil || !strings.Contains(string(out), hosts[i+1]) {
			t.Fatalf("%v: %s", err, out)
		}
	}
	at := token + all + cert
	servers, said := make([]*osexec.Cmd, 3), make([]*output, 3)
	for i := range 3 {
		servers[i], said[i] = background(t, "-db", dirs[i], "serve")
	}
	said[1].wait(t, "following", 1)
	said[2].wait(t, "following", 1)
	if out := run(t, dirs[0], `CREATE TOKEN FOR user`); !strings.Contains(out, "@"+all+"?") {
		t.Fatal("a token's address lacks the servers:", out)
	}

	k, err := local.DialNetwork(at)
	if err != nil {
		t.Fatal(err)
	}
	saved := 0
	insert := func() error {
		_, err := k.Exec(`INSERT INTO t {id: $1}`, saved+1)
		if err == nil {
			saved++
		}
		return err
	}
	kill := time.AfterFunc(400*time.Millisecond, func() { servers[0].Process.Kill() })
	defer kill.Stop()
	for err == nil {
		err = insert()
	}
	k.Close()
	servers[0].Wait()
	os.Remove(local.Path(dirs[0]))
	killed := time.Now()
	if k, err = local.DialNetwork(at); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d saved, another leads after %v", saved, time.Since(killed))
	ids := func(rows [][]any) (n int) {
		for _, r := range rows {
			var id int
			if fmt.Sscan(fmt.Sprint(r[0]), &id); id <= saved {
				n++
			}
		}
		return n
	}
	rs, err := k.Exec(`FIND RECORDS IN t LIMIT 1000000`)
	if err != nil || saved < 10 || ids(rs[0].Rows) != saved {
		t.Fatalf("%d of %d are left: %v", ids(rs[0].Rows), saved, err)
	}
	if _, err := k.Exec(`INSERT INTO t {id: 9999999}`); err != nil {
		t.Fatal(err)
	}
	k.Close()

	servers[0], said[0] = background(t, "-db", dirs[0], "serve")
	said[0].wait(t, "following", 1)
	for late := time.Now().Add(10 * time.Second); !strings.Contains(run(t, dirs[0], `FIND RECORDS IN t WHERE id = 9999999`), "9999999"); {
		if time.Now().After(late) {
			t.Fatal("it does not get what it missed")
		}
	}
	refused("only be read", "-db", dirs[0], "-c", `INSERT INTO t {id: 5000000}`)
	// The clients in other languages find the one that leads, with the others there too.
	clients, err := filepath.Abs("../../clients")
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range [][]string{
		{"python3", "-c", `
import sys
sys.path.insert(0, sys.argv[1] + "/python")
import aurex
with aurex.connect(sys.argv[2]) as db: db.execute("INSERT INTO t {id: $1}", 6000000)
try: aurex.connect(sys.argv[2].replace("user:", "user:x"))
except aurex.AurexError as e: assert "login refused" in str(e), e
else: raise SystemExit("connected")
for bad in ",", ",,b:1":
    try: aurex.connect(sys.argv[2].replace("?", bad + "?"))
    except ValueError as e: assert "looks like" in str(e), e
    else: raise SystemExit("connected")
`, clients, at},
		{"node", "--input-type=module", "-e", `
const [clients, at] = process.argv.slice(-2);
const { connect } = await import(clients + "/node/aurex.mjs");
const db = await connect(at);
await db.execute("INSERT INTO t {id: $1}", 6000001);
db.close();
for (const [where, want] of [[at.replace("user:", "user:x"), "login refused"], [at.replace("?", ",?"), "looks like"]]) {
  const said = await connect(where).then(() => "connected", (err) => err.message);
  if (!said.includes(want)) throw new Error(said);
}
`, "--", clients, at},
	} {
		if _, err := osexec.LookPath(c[0]); err != nil {
			t.Log(err)
			continue
		}
		if out, err := osexec.Command(c[0], c[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", c[0], err, out)
		}
		id := fmt.Sprint(6000000 + i)
		if out := run(t, at, `FIND RECORDS IN t WHERE id = `+id); !strings.Contains(out, id) {
			t.Fatal(c[0], out)
		}
	}
	for i, s := range servers {
		if s.Process.Signal(os.Interrupt); s.Wait() != nil {
			t.Errorf("%s: %s", filepath.Base(dirs[i]), said[i].b.String())
		}
		if strings.Contains(said[i].b.String(), "aurex://") {
			t.Error("shows the secret")
		}
	}
	// One can be taken out of the cluster, for example if the others are lost for good.
	if out, err := command("-db", dirs[2], "promote").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	run(t, dirs[2], `INSERT INTO t {id: 5000000}`)
}
