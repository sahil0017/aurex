package local

import (
	"errors"
	"fmt"
	"math/rand"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

// place is a database with a server on the network.
type place struct {
	t       *testing.T
	fs      *vfs.MemFS
	dir, at string
	stop    func()
}

func (p *place) start() {
	p.t.Helper()
	db, err := aurex.Open("/db", aurex.Options{Engine: engine.Options{FS: p.fs}})
	if err != nil {
		p.t.Fatal(err)
	}
	s, err := Listen(db, p.dir)
	if err != nil {
		p.t.Fatal(err)
	}
	if p.at == "" {
		p.at = "127.0.0.1:0"
	}
	addr, _, err := s.ListenNetwork(p.at)
	if err != nil {
		p.t.Fatal(err)
	}
	p.at = addr.String() // the same after a restart
	served := make(chan error, 1)
	go func() { served <- s.Serve() }()
	p.stop = func() {
		p.stop = func() {}
		if err := errors.Join(s.Close(), <-served, db.Close()); err != nil {
			p.t.Error(err)
		}
	}
}

func newPlace(t *testing.T) *place {
	t.Helper()
	dir, err := os.MkdirTemp("", "ax")
	if err != nil {
		t.Fatal(err)
	}
	p := &place{t: t, fs: vfs.NewMem(), dir: dir}
	p.start()
	t.Cleanup(func() { p.stop(); os.RemoveAll(dir) })
	return p
}

func (p *place) owner() *Client { p.t.Helper(); return dial(p.t, p.dir, "user", false) }

// address runs a statement that gives one, and puts in where the server really is.
func (p *place) address(k *Client, statement string) string {
	p.t.Helper()
	rs, err := k.Exec(statement)
	if err != nil {
		p.t.Fatal(err)
	}
	return strings.Replace(rs[len(rs)-1].Rows[0][1].(string), "localhost:"+aurex.DefaultPort, p.at, 1)
}

func text(t *testing.T, k *Client, statement string) string {
	t.Helper()
	rs, err := k.Exec(statement)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return fmt.Sprint(rs[len(rs)-1])
}

func has(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Fatalf("no %q in %s", w, got)
		}
	}
}

func inTenant(t *testing.T, p *place, tenant string) *Client {
	t.Helper()
	k, err := DialTenant(p.dir, tenant, "user", false)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func fail(t *testing.T, k *Client, statement, want string) {
	t.Helper()
	_, err := k.Exec(statement)
	wantErr(t, err, want)
	if strings.Contains(err.Error(), "aurex_") {
		t.Fatal("shows a token:", err)
	}
}

func TestShards(t *testing.T) {
	front, eu, us := newPlace(t), newPlace(t), newPlace(t)
	f, e := front.owner(), eu.owner()
	host := eu.address(e, `CREATE TOKEN TO HOST TENANTS`)
	do(t, e, `CREATE TENANT own; REMEMBER eu.secret = 1`)
	do(t, f, `REGISTER AGENT bot; CREATE TENANT near; REMEMBER front.secret = 1`)

	fail(t, f, `CREATE TENANT acme ON eu`, "does not exist")
	fail(t, f, `ADD SHARD eu AT "nonsense"`, "CREATE TOKEN TO HOST")
	fail(t, f, `ADD SHARD eu AT "`+eu.address(e, `CREATE TOKEN FOR user`)+`"`, "CREATE TOKEN TO HOST")
	fail(t, f, `ADD SHARD eu AT "`+strings.Replace(host, "aurex_", "aurex_x", 1)+`"`, "login refused")
	fail(t, e, `ADD SHARD me AT "`+host+`"`, "the same database")
	do(t, f, `ADD SHARD eu AT "`+host+`"; ADD SHARD us AT "`+us.address(us.owner(), `CREATE TOKEN TO HOST TENANTS`)+`"`)
	fail(t, f, `BEGIN; CREATE TENANT acme ON eu`, "inside BEGIN")
	do(t, f, `CREATE TENANT acme ON eu; CREATE TENANT far ON us`)
	fail(t, f, `CREATE TENANT acme ON us`, "already exists")
	fail(t, f, `CREATE TENANT own ON eu`, "already exists") // the shard's own is not touched
	fail(t, f, `DROP SHARD eu`, "acme is on shard eu")
	fail(t, f, `USE TENANT acme`, "is on shard eu")
	if got := text(t, f, `INSPECT SHARDS`); strings.Contains(got, "aurex_") || !strings.Contains(got, eu.at) {
		t.Fatal(got)
	}
	has(t, text(t, f, `INSPECT TENANTS`), "acme", "eu", "far", "us", "near")

	// The owner works in it through the first server, as with any tenant.
	a := inTenant(t, front, "acme")
	do(t, a, `CREATE COLLECTION t WITH SCHEMA {id: INT PRIMARY KEY}; INSERT INTO t {id: 41}; REGISTER AGENT bot; BEGIN; INSERT INTO t {id: 42}; COMMIT`)
	big := strings.Repeat("x", 3<<20) // more than one read, both ways
	do(t, a, `REMEMBER a.big = "`+big+`"`)
	if got := text(t, a, `RECALL a`); !strings.Contains(got, big) {
		t.Fatal("a large answer was cut")
	}
	fail(t, a, `USE TENANT NONE; INSPECT TENANTS`, "")
	fail(t, a, `USE TENANT own`, "belongs to tenant acme")
	has(t, text(t, f, `INSPECT DATABASE`), "intact")
	has(t, text(t, e, `INSPECT DATABASE`), "intact")

	// A token of the tenant has the shard's own address, and works at the first server too.
	rs, err := a.Exec(`CREATE TOKEN FOR bot`)
	if err != nil {
		t.Fatal(err)
	}
	direct := rs[0].Rows[0][1].(string)
	has(t, direct, "@"+eu.at+"?")
	_, frontCert, _ := strings.Cut(front.address(f, `CREATE TOKEN FOR bot`), "?")
	before, _, _ := strings.Cut(direct, "@")
	for _, at := range []string{direct, before + "@" + front.at + "?" + frontCert} {
		k, err := DialNetwork(at)
		if err != nil {
			t.Fatal(err)
		}
		if k.Agent() != "bot" || k.Tenant() != "acme" {
			t.Fatal(k.Agent(), k.Tenant())
		}
		has(t, text(t, k, `FIND RECORDS IN t`), "41", "42")
		fail(t, k, `CREATE TOKEN FOR bot`, "locked")
		do(t, a, `LIMIT AGENT bot NONE`)
		k.Close()
	}
	if _, err := DialNetwork(strings.Replace(before, "bot:", "user:", 1) + "@" + front.at + "?" + frontCert); err == nil {
		t.Fatal("logged in as another agent")
	}

	// The token for hosting opens nothing else.
	if _, err := DialNetwork(host); err == nil {
		t.Fatal("logged in with a token for hosting")
	}
	h, err := parseAddress(host)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []hello{
		{Tenant: "own", Agent: "user"}, {Follow: true}, {Agent: "user"},
		{Host: &aurex.HostCall{Do: "drop", For: "x", Tenant: "acme", ID: idOf(t, before)}},
		{Host: &aurex.HostCall{Do: "create", For: "x", Tenant: "a\x00b", ID: "a\x00b"}},
		{Host: &aurex.HostCall{Do: "create", For: "x", Tenant: "other", ID: idOf(t, before)}},
	} {
		q.Token = h.token
		if k, err := h.dial(t.Context(), q); err == nil {
			t.Fatalf("allowed %+v: %+v", q, k.last)
		}
	}
	has(t, text(t, a, `FIND RECORDS IN t`), "41")

	do(t, f, `LIMIT TENANT acme TO 1 MB`)
	fail(t, a, `REMEMBER a.more = "`+big[:100000]+`"`, "limit of 1 MB")
	do(t, f, `LIMIT TENANT acme NONE`)
	do(t, a, `INSERT INTO t {id: 43}`)

	// Without its server a tenant is away, and the others are not.
	eu.stop()
	if _, err := DialTenant(front.dir, "acme", "user", false); err == nil {
		t.Fatal("connected to nothing")
	}
	fail(t, f, `DROP TENANT acme`, "shard eu")
	has(t, text(t, f, `INSPECT TENANTS`), "acme")
	do(t, inTenant(t, front, "far"), `REMEMBER x.y = 1`)
	do(t, inTenant(t, front, "near"), `REMEMBER x.y = 1`)
	eu.start()
	front.stop() // the direct way needs only the shard
	k, err := DialNetwork(direct)
	if err != nil {
		t.Fatal(err)
	}
	has(t, text(t, k, `FIND RECORDS IN t`), "41", "42", "43")
	front.start()
	f, e = front.owner(), eu.owner()

	// The shard's owner can end it, also for sessions that are open.
	a = inTenant(t, front, "acme")
	do(t, e, `REVOKE TOKENS TO HOST TENANTS`)
	fail(t, a, `RECALL *`, "login refused")
	has(t, text(t, k, `FIND RECORDS IN t`), "41")
	fail(t, f, `DROP TENANT acme`, "login refused")
	do(t, f, `ADD SHARD eu AT "`+eu.address(e, `CREATE TOKEN TO HOST TENANTS`)+`"`)
	has(t, text(t, inTenant(t, front, "acme"), `FIND RECORDS IN t`), "41")

	do(t, f, `DROP TENANT acme`)
	fail(t, k, `RECALL *`, "dropped")
	if _, err := DialNetwork(direct); err == nil {
		t.Fatal("logged in to a tenant that was dropped")
	}
	do(t, f, `DROP SHARD eu`)
	has(t, text(t, e, `INSPECT TENANTS`), "1 tenant", "own")
}

func idOf(t *testing.T, before string) string {
	_, s, _ := strings.Cut(before, "aurex_")
	id, _, ok := strings.Cut(s, ".")
	if !ok || len(id) != 16 {
		t.Fatal("no id in the token")
	}
	return id
}

// The first server stops between making a tenant on the shard and putting it on its list,
// or between removing both.
func TestShardInterrupted(t *testing.T) {
	front, eu := newPlace(t), newPlace(t)
	f, e := front.owner(), eu.owner()
	do(t, f, `ADD SHARD eu AT "`+eu.address(e, `CREATE TOKEN TO HOST TENANTS`)+`"`)
	front.stop()
	early := front.fs.AfterCrash(rand.New(rand.NewSource(1)))
	front.start()
	f = front.owner()
	do(t, f, `CREATE TENANT acme ON eu`)
	do(t, inTenant(t, front, "acme"), `REMEMBER x.y = 1`)
	front.stop()
	late := front.fs.AfterCrash(rand.New(rand.NewSource(1)))

	front.fs = early // which knows nothing of the tenant
	front.start()
	f = front.owner()
	if _, err := DialTenant(front.dir, "acme", "user", false); err == nil {
		t.Fatal("found a tenant that is not on the list")
	}
	has(t, text(t, f, `CREATE TENANT acme ON eu`), "already")
	has(t, text(t, inTenant(t, front, "acme"), `RECALL x`), "x.y")
	do(t, f, `DROP TENANT acme`)
	front.stop()

	front.fs = late // which still has what is gone
	front.start()
	f = front.owner()
	if _, err := DialTenant(front.dir, "acme", "user", false); err == nil {
		t.Fatal("found a tenant that was dropped")
	}
	do(t, f, `DROP TENANT acme; CREATE TENANT acme ON eu`)
	has(t, text(t, inTenant(t, front, "acme"), `RECALL *`), "0 claims")
}

// Two databases that are each other's shards, with a list that sends clients in a circle.
func TestShardsInACircle(t *testing.T) {
	a, b := newPlace(t), newPlace(t)
	ka, kb := a.owner(), b.owner()
	toA, toB := a.address(ka, `CREATE TOKEN TO HOST TENANTS`), b.address(kb, `CREATE TOKEN TO HOST TENANTS`)
	do(t, ka, `ADD SHARD b AT "`+toB+`"; CREATE TENANT one ON b`)
	do(t, kb, `ADD SHARD a AT "`+toA+`"; CREATE TENANT two ON a`)
	do(t, inTenant(t, a, "one"), `REMEMBER x.y = 1`)
	do(t, inTenant(t, b, "two"), `REMEMBER x.y = 1`)
	c, err := net.Dial("unix", Path(a.dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newClient(c, hello{Agent: "user", Tenant: "one", Hops: maxHops}); err == nil || !strings.Contains(err.Error(), "from one to another") {
		t.Fatal(err)
	}
}

// Closing a server does not wait for a shard that does not answer.
func TestStopWhilePassingOn(t *testing.T) {
	front, eu := newPlace(t), newPlace(t)
	do(t, front.owner(), `ADD SHARD eu AT "`+eu.address(eu.owner(), `CREATE TOKEN TO HOST TENANTS`)+`"; CREATE TENANT acme ON eu`)
	eu.stop()
	l, err := net.Listen("tcp", eu.at)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("unix", Path(front.dir))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintln(c, `{"Agent":"user","Tenant":"acme"}`)
	silent, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	begun := time.Now()
	front.stop()
	if d := time.Since(begun); d > 3*time.Second {
		t.Fatal("took", d)
	}
}
