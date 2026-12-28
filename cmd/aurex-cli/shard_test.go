package main

import (
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/server/local"
)

// A tenant is on a shard of three real servers. The one that leads is killed, and the tenant
// can still be used through the first database, whose own server knows nothing of that.
func TestShardOnACluster(t *testing.T) {
	front := folder(t)
	var hosts, dirs []string
	var held []net.Listener
	for i := range 4 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, l) // all at once, so that they differ
		hosts = append(hosts, l.Addr().String())
		dirs = append(dirs, front+strings.Repeat("s", i+1))
		d := dirs[i]
		t.Cleanup(func() { gone(t, d) })
	}
	for _, l := range held {
		l.Close()
	}
	at := hosts[3] // of the first database
	hosts, dirs = hosts[:3], dirs[:3]
	ok := func(args ...string) string {
		t.Helper()
		out, err := command(args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
		return string(out)
	}
	find := func(pattern, in string) string {
		t.Helper()
		got := regexp.MustCompile(pattern).FindString(in)
		if got == "" {
			t.Fatalf("no %s in %s", pattern, in)
		}
		return got
	}
	all := strings.Join(hosts, ",")
	run(t, dirs[0], `RECALL *`)
	joins := regexp.MustCompile(`aurex://cluster:[^']*`).FindAllString(ok("-db", dirs[0], "cluster", all), -1)
	for i, j := range joins {
		ok("-db", dirs[i+1], "join", j)
	}
	servers, said := make([]*osexec.Cmd, 3), make([]*output, 3)
	for i := range 3 {
		servers[i], said[i] = background(t, "-db", dirs[i], "serve")
	}
	said[1].wait(t, "following", 1)
	said[2].wait(t, "following", 1)
	host := find(`aurex://host:\S*`, run(t, dirs[0], `CREATE TOKEN TO HOST TENANTS`))
	if !strings.Contains(host, all) {
		t.Fatal("the address lacks the servers")
	}

	// Without a server of its own yet, the command reaches the shard by itself.
	run(t, front, `ADD SHARD eu AT "`+host+`"; CREATE TENANT acme ON eu`)
	ok("-db", front, "-tenant", "acme", "-c", `REMEMBER a.first = 1`)
	_, serving := background(t, "-db", front, "-listen", at, "serve")
	serving.wait(t, "listening", 1)
	ok("-db", front, "-tenant", "acme", "-c", `REMEMBER a.second = 2`)
	token := find(`aurex://user:\S*`, ok("-db", front, "-tenant", "acme", "-c", `CREATE TOKEN FOR user`))
	if !strings.Contains(token, "@"+all+"?") {
		t.Fatal("a token's address is not that of the shard:", token)
	}
	cert := find(`cert=[0-9a-f]{64}`, serving.b.String())
	passed := token[:strings.Index(token, "@")] + "@" + at + "?" + cert

	servers[0].Process.Kill()
	servers[0].Wait()
	os.Remove(local.Path(dirs[0]))
	ok("-db", front, "-tenant", "acme", "-c", `REMEMBER a.third = 3`)
	for _, db := range []string{token, passed} {
		if out := run(t, db, `RECALL a`); !strings.Contains(out, "a.first") || !strings.Contains(out, "a.second") || !strings.Contains(out, "a.third") {
			t.Fatal(out)
		}
	}
	run(t, front, `CREATE TENANT other ON eu; LIMIT TENANT acme TO 60 SECONDS; DROP TENANT acme`)
	if out, err := command("-db", token, "-c", "RECALL *").CombinedOutput(); err == nil {
		t.Fatalf("still there: %s", out)
	}

	// Clients in other languages need not know that they are passed on.
	token = find(`aurex://user:\S*`, ok("-db", front, "-tenant", "other", "-c", `CREATE TOKEN FOR user`))
	passed = token[:strings.Index(token, "@")] + "@" + at + "?" + cert
	clients, err := filepath.Abs("../../clients")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][]string{
		{"python3", "-c", `
import sys
sys.path.insert(0, sys.argv[1] + "/python")
import aurex
with aurex.connect(sys.argv[2]) as db:
    db.execute("REMEMBER p.x = $1", 1)
    assert len(db.rows("RECALL p")) == 1
with aurex.connect(sys.argv[3], agent="user") as db: pass
`, clients, passed, front},
		{"node", "--input-type=module", "-e", `
const [clients, at] = process.argv.slice(-2);
const { connect } = await import(clients + "/node/aurex.mjs");
const db = await connect(at);
await db.execute("REMEMBER n.x = $1", 1);
if ((await db.rows("RECALL n")).length !== 1) throw new Error("rows");
db.close();
`, "--", clients, passed},
	} {
		if _, err := osexec.LookPath(c[0]); err != nil {
			t.Log(err)
			continue
		}
		if out, err := osexec.Command(c[0], c[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", c[0], err, out)
		}
	}
}
