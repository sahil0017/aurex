package local

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

// network starts a server and returns a function giving an agent's address.
func network(t *testing.T) (dir, at string, address func(agent string) string) {
	t.Helper()
	db, err := aurex.Open("/db", aurex.Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	if dir, err = os.MkdirTemp("", "ax"); err != nil { // t.TempDir can be too long for a socket
		t.Fatal(err)
	}
	s, err := Listen(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	addr, _, err := s.ListenNetwork("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve() }()
	t.Cleanup(func() {
		if err := errors.Join(s.Close(), <-served, db.Close(), os.RemoveAll(dir)); err != nil {
			t.Error(err)
		}
	})
	owner := dial(t, dir, "user", false)
	return dir, addr.String(), func(agent string) string {
		rs, err := owner.Exec(`CREATE TOKEN FOR ` + agent)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Replace(rs[0].Rows[0][1].(string), "localhost:"+aurex.DefaultPort, addr.String(), 1)
	}
}

func TestNetwork(t *testing.T) {
	dir, at, address := network(t)
	owner := dial(t, dir, "user", false)
	do(t, owner, `REGISTER AGENT bot SANDBOXED; REGISTER AGENT app; REMEMBER x.big = 9007199254740993`)
	app := address("app")
	k, err := DialNetwork(app)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if out := do(t, k, `RECALL x`); k.Agent() != "app" || !strings.Contains(out, "9007199254740993") {
		t.Fatal(k.Agent(), out)
	}
	// Far more than a login may be.
	if _, err := k.Exec(`REMEMBER x.long = $1`, strings.Repeat("long ", 100_000)); err != nil {
		t.Fatal(err)
	}
	_, err = k.Exec(`USE AGENT user`)
	wantErr(t, err, "locked")
	_, err = k.Exec(`CREATE TOKEN FOR user`)
	wantErr(t, err, "locked")
	b, err := DialNetwork(address("bot"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	_, err = b.Exec(`REMEMBER x.y = 1`)
	wantErr(t, err, "sandboxed")

	token := app[len("aurex://app:"):strings.Index(app, "@")]
	old, err := DialNetwork(strings.Replace(app, "app:", "", 1)) // as earlier versions gave it
	if err != nil || old.Agent() != "app" {
		t.Fatal(err)
	}
	old.Close()
	do(t, owner, `REGISTER AGENT "a b@c:d/é"`)
	odd, err := DialNetwork(address(`"a b@c:d/é"`))
	if err != nil || odd.Agent() != "a b@c:d/é" {
		t.Fatal(err)
	}
	odd.Close()
	cert := app[strings.Index(app, "cert=")+5:]
	for bad, want := range map[string]string{
		strings.Replace(app, token, token[:len(token)-2]+"zz", 1): "login refused",
		strings.Replace(app, cert, strings.Repeat("0", 64), 1):    "not the expected server",
		strings.Replace(app, "?cert="+cert, "", 1):                "looks like",
		strings.Replace(app, "app:", "bot:", 1):                   "login refused", // the token of another agent
		strings.Replace(app, token, "", 1):                        "looks like",
		"aurex://" + at:                                           "looks like",
		"aurex://%zz":                                             "looks like",
	} {
		if _, err := DialNetwork(bad); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), token[:20]) {
			t.Fatalf("got %v, want %q without the token", err, want)
		}
	}
	do(t, owner, `REVOKE TOKENS FOR app`)
	_, err = k.Exec(`RECALL x`)
	wantErr(t, err, "refused")
}

func TestStrangersOnTheNetwork(t *testing.T) {
	_, at, address := network(t)
	raw := func() net.Conn {
		c, err := tls.Dial("tcp", at, &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(5 * time.Second))
		return c
	}
	for _, say := range []string{
		"{\"Agent\":\"user\",\"Locked\":false}\n", // as on the socket
		"{\"Token\":\"\"}\n", "nonsense\n", "null\n", "{\"AQL\":\"RECALL *\"}\n",
		strings.Repeat("x", 1<<20), // refused long before the end
	} {
		c := raw()
		io.WriteString(c, say)
		b, _ := io.ReadAll(c)
		if s := string(b); strings.Contains(s, `"Error":""`) || len(say) < 100 && !strings.Contains(s, "refused") && !strings.Contains(s, "invalid") {
			t.Fatalf("%.50q got %q", say, s)
		}
		c.Close()
	}
	plain, err := net.Dial("tcp", at)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(plain, "{\"Token\":\"x\"}\n")
	plain.SetDeadline(time.Now().Add(5 * time.Second))
	if b, _ := io.ReadAll(plain); strings.Contains(string(b), "Results") {
		t.Fatal("answered without encryption")
	}
	plain.Close()
	// Those who connect and say nothing cannot take every place for good.
	var idle []net.Conn
	for range maxStranger + 20 {
		if c, err := net.Dial("tcp", at); err == nil {
			idle = append(idle, c)
		}
	}
	for _, c := range idle {
		c.Close()
	}
	a := address("user")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		k, err := DialNetwork(a)
		if err == nil {
			k.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

func TestTenants(t *testing.T) {
	dir, at, _ := network(t)
	owner := dial(t, dir, "user", false)
	do(t, owner, `REMEMBER x.of = "root"; CREATE TENANT acme`)
	k, err := DialTenant(dir, "acme", "user", false)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	do(t, k, `REMEMBER x.of = "acme"; REGISTER AGENT bot`)
	if out := do(t, k, `RECALL *`); k.Tenant() != "acme" || strings.Contains(out, "root") {
		t.Error(k.Tenant(), out)
	}
	_, err = DialTenant(dir, "nobody", "user", false)
	wantErr(t, err, "does not exist")
	_, err = DialTenant(dir, "acme", "stranger", false)
	wantErr(t, err, "not registered")

	rs, err := k.Exec(`CREATE TOKEN FOR bot`)
	if err != nil {
		t.Fatal(err)
	}
	far, err := DialNetwork(strings.Replace(rs[0].Rows[0][1].(string), "localhost:"+aurex.DefaultPort, at, 1))
	if err != nil {
		t.Fatal(err)
	}
	defer far.Close()
	if out := do(t, far, `RECALL *`); far.Tenant() != "acme" || far.Agent() != "bot" || strings.Contains(out, "root") {
		t.Error(far.Tenant(), far.Agent(), out)
	}
	do(t, owner, `DROP TENANT acme`)
	_, err = far.Exec(`RECALL *`)
	wantErr(t, err, "was dropped")
}
