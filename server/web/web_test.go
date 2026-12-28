package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

type page struct {
	t        *testing.T
	s        *Server
	key, tab string
	branch   string
	open     bool
}

func serve(t *testing.T) (*Server, *aurex.Session) {
	t.Helper()
	db, err := aurex.Open("/db", aurex.Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Listen(db, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve() }()
	root, err := db.Session("user", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		root.Close()
		if err := s.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, root
}

func exec(t *testing.T, s *aurex.Session, q string) []*aurex.Result {
	t.Helper()
	rs, err := s.Exec(q)
	if err != nil {
		t.Fatal(q, err)
	}
	return rs
}

func tokenFor(t *testing.T, root *aurex.Session, agent string) (token, address string) {
	t.Helper()
	row := exec(t, root, "CREATE TOKEN FOR "+agent)[0].Rows[0]
	return row[0].(string), row[1].(string)
}

type got struct {
	Results []struct {
		Message string
		Rows    [][]any
		Total   int
	}
	Error, Key, Agent, Branch string
	InTransaction             bool
}

func (p *page) post(path string, body any, change ...func(*http.Request)) (int, got) {
	p.t.Helper()
	b, _ := json.Marshal(body)
	r, _ := http.NewRequest("POST", "http://"+p.s.Addr().String()+path, bytes.NewReader(b))
	r.Header.Set("X-Aurex-Key", p.key)
	r.Header.Set("X-Aurex-Tab", p.tab)
	for _, f := range change {
		f(r)
	}
	a, err := http.DefaultClient.Do(r)
	if err != nil {
		p.t.Fatal(err)
	}
	defer a.Body.Close()
	text, _ := io.ReadAll(a.Body)
	var out got
	if json.Unmarshal(text, &out) != nil {
		out.Error = string(text)
	}
	return a.StatusCode, out
}

func (p *page) run(q string, args ...any) got {
	p.t.Helper()
	m := map[string]any{}
	for i, v := range args {
		m[string(rune('1'+i))] = v
	}
	_, g := p.post("/api/run", map[string]any{"AQL": q, "Args": m, "Branch": p.branch, "InTransaction": p.open})
	p.branch, p.open = g.Branch, g.InTransaction
	return g
}

func (p *page) login(token string) {
	p.t.Helper()
	code, g := p.post("/api/login", map[string]string{"Token": token})
	if code != 200 || g.Key == "" {
		p.t.Fatal(code, g.Error)
	}
	p.key = g.Key
}

func TestPage(t *testing.T) {
	s, root := serve(t)
	token, address := tokenFor(t, root, "user")
	a := &page{t: t, s: s, tab: "a"}
	if code, g := a.post("/api/run", map[string]string{"AQL": "RECALL *"}); code != 401 || g.Results != nil {
		t.Fatal("ran without a login:", code, g)
	}
	for _, bad := range []string{"", "x", token + "x", "aurex://@localhost", strings.Replace(address, "user:", "other:", 1)} {
		if code, g := a.post("/api/login", map[string]string{"Token": bad}); code != 401 || g.Key != "" {
			t.Fatalf("%q logged in", bad)
		}
	}
	a.login(strings.Replace(address, "user:", "", 1)) // as earlier versions gave it
	a.login(address)
	g := a.run(`CREATE TABLE t (id INT PRIMARY KEY, n TEXT); INSERT INTO t (id, n) VALUES (9007199254740993, $1), (2, 'x'); SELECT * FROM t`, "it's")
	if g.Error != "" || len(g.Results) != 3 || g.Results[2].Rows[1][0] != "9007199254740993" || g.Results[2].Rows[1][1] != "it's" || g.Results[2].Rows[0][0] != 2.0 {
		t.Fatalf("%+v", g)
	}
	if g := a.run(`SELECT * FROM t; SELECT * FROM nothing`); len(g.Results) != 1 || !strings.Contains(g.Error, "does not exist") {
		t.Fatalf("%+v", g)
	}
	if _, g := a.post("/api/run", map[string]any{"AQL": "SELECT * FROM t", "Max": 1}); len(g.Results[0].Rows) != 1 || g.Results[0].Total != 2 {
		t.Fatalf("%+v", g)
	}

	// Each open page has a session of its own, and keeps its branch if that is lost.
	b := &page{t: t, s: s, key: a.key, tab: "b"}
	a.run(`BRANCH idea`)
	if b.run(`REMEMBER x.y = 1`); b.branch != "main" || a.branch != "idea" {
		t.Fatal(a.branch, b.branch)
	}
	c := &page{t: t, s: s, key: a.key, tab: "c", branch: "idea"}
	if g := c.run(`REMEMBER p.q = 1`); g.Error != "" || g.Branch != "idea" {
		t.Fatalf("%+v", g)
	}
	d := &page{t: t, s: s, key: a.key, tab: "d", branch: "gone"}
	if g := d.run(`REMEMBER p.q = 2`); !strings.Contains(g.Error, "nothing was run") {
		t.Fatalf("%+v", g)
	}
	e := &page{t: t, s: s, key: a.key, tab: "e", open: true}
	if g := e.run(`REMEMBER p.q = 3`); g.Error != lost {
		t.Fatalf("%+v", g)
	}
	if n := len(exec(t, root, `RECALL p.q INCLUDE ALL`)[0].Rows); n != 0 {
		t.Fatal(n, "claims were written to main")
	}

	// A login ends when the token is revoked, or by logging out.
	exec(t, root, `REVOKE TOKENS FOR user`)
	if code, _ := a.post("/api/run", map[string]string{"AQL": "RECALL *"}); code != 401 {
		t.Fatal("still logged in:", code)
	}
	token, _ = tokenFor(t, root, "user")
	a.login(token)
	a.run(`RECALL *`)
	a.post("/api/logout", nil)
	if code, _ := a.post("/api/run", map[string]string{"AQL": "RECALL *"}); code != 401 {
		t.Fatal("logged in after logging out:", code)
	}
}

func TestPermissions(t *testing.T) {
	s, root := serve(t)
	exec(t, root, `CREATE TABLE secret (id INT PRIMARY KEY); REGISTER AGENT bot; REVOKE ALL FROM bot`)
	token, _ := tokenFor(t, root, "bot")
	p := &page{t: t, s: s, tab: "a"}
	p.login(token)
	for _, q := range []string{`SELECT * FROM secret`, `USE AGENT user`, `GRANT ALL TO bot`} {
		if g := p.run(q); g.Error == "" {
			t.Error("bot could run", q)
		}
	}
}

func TestIdle(t *testing.T) {
	s, root := serve(t)
	s.IdleTransaction = 50 * time.Millisecond
	token, _ := tokenFor(t, root, "user")
	p := &page{t: t, s: s, tab: "a"}
	p.login(token)
	if g := p.run(`BEGIN; REMEMBER a.b = 1`); g.Error != "" || !g.InTransaction {
		t.Fatalf("%+v", g)
	}
	exec(t, root, `REMEMBER c.d = 1`) // waits until the transaction is over
	if g := p.run(`REMEMBER a.b = 2; COMMIT`); g.Error != lost || g.InTransaction {
		t.Fatalf("%+v", g)
	}
	if g := p.run(`RECALL a.b INCLUDE ALL`); g.Error != "" || len(g.Results[0].Rows) != 0 {
		t.Fatalf("%+v", g)
	}
	s.mu.Lock()
	s.IdleLogin = 0
	s.mu.Unlock()
	if code, _ := p.post("/api/run", map[string]string{"AQL": "RECALL *"}); code != 401 {
		t.Fatal("an old login still works")
	}
}

// Leaving stops what is running.
func TestStop(t *testing.T) {
	s, root := serve(t)
	token, _ := tokenFor(t, root, "user")
	p := &page{t: t, s: s, tab: "a"}
	p.login(token)
	r, _ := http.NewRequest("POST", "http://"+s.Addr().String()+"/api/run", strings.NewReader(`{"AQL":"WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 4000000) SELECT COUNT(*) FROM n a JOIN n b ON a.i = b.i"}`))
	r.Header.Set("X-Aurex-Key", p.key)
	r.Header.Set("X-Aurex-Tab", p.tab)
	if _, err := (&http.Client{Timeout: 50 * time.Millisecond}).Do(r); err == nil {
		t.Skip("it finished before it could be stopped")
	}
	start := time.Now()
	if g := p.run(`RECALL *`); g.Error != "" {
		t.Fatal(g.Error)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatal("waited", d)
	}
}

// Only pages from this server, opened by a name of this computer, are answered.
func TestStrangers(t *testing.T) {
	s, root := serve(t)
	token, _ := tokenFor(t, root, "user")
	p := &page{t: t, s: s, tab: "a"}
	login := map[string]string{"Token": token}
	for host, want := range map[string]int{"localhost": 200, "LOCALHOST:7879": 200, "127.0.0.1:1": 200, "[::1]:7879": 200, "evil.example": 403, "localhost.evil.example": 403, "192.168.1.5:7879": 403, "": 200} {
		if code, _ := p.post("/api/login", login, func(r *http.Request) { r.Host = host }); code != want {
			t.Errorf("host %q: %d, want %d", host, code, want)
		}
	}
	for origin, want := range map[string]int{"http://" + s.Addr().String(): 200, "http://evil.example": 403, "null": 403, "http://localhost:3000": 403} {
		if code, _ := p.post("/api/login", login, func(r *http.Request) { r.Header.Set("Origin", origin) }); code != want {
			t.Errorf("origin %q: %d, want %d", origin, code, want)
		}
	}
	if code, _ := p.post("/api/login", map[string]string{"Token": strings.Repeat("x", maxLogin)}); code != 413 {
		t.Error("a long login gave", code)
	}
	for _, f := range []string{"/", "/app.js", "/core.js", "/parts.js", "/editor.js", "/grid.js", "/app.css", "/icon.svg"} {
		r, err := http.Get("http://" + s.Addr().String() + f)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 200 || !strings.Contains(r.Header.Get("Content-Security-Policy"), "default-src 'none'") {
			t.Error(f, r.StatusCode, r.Header)
		}
	}
}
