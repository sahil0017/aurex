package aurex

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/core/engine"
)

func (e *env) token(name string) string {
	e.t.Helper()
	rs, err := e.s.Exec(`CREATE TOKEN FOR ` + name)
	if err != nil {
		e.t.Fatal(err)
	}
	return rs[0].Rows[0][0].(string)
}

func TestTokens(t *testing.T) {
	e := setup(t)
	e.has(`REGISTER AGENT app; REGISTER AGENT bot SANDBOXED`)
	e.fails(`CREATE TOKEN FOR nobody`, "not registered")
	app, spare, bot := e.token("app"), e.token("app"), e.token("bot")
	e.has(`INSPECT AGENTS`, "app false 1 2", "bot true 1 1", "user false 1 0")
	for _, bad := range []string{"", "aurex_", "x", app[:len(app)-1], app + "x", strings.ToUpper(app)} {
		if _, err := e.db.Login(bad); !errors.Is(err, agent.ErrLogin) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	login := func(token, name string) *Session {
		s, err := e.db.Login(token)
		if err != nil || s.Agent() != name {
			t.Fatal(err)
		}
		return s
	}
	a, a2, b := login(app, "app"), login(spare, "app"), login(bot, "bot")
	do(t, a, `REMEMBER x.y = 1`)
	fails(t, b, `REMEMBER x.z = 1`, "sandboxed")
	for _, s := range []*Session{a, b, e.session("user", true)} {
		for _, q := range []string{`CREATE TOKEN FOR user`, `REVOKE TOKENS FOR app`, `LIMIT AGENT app NONE`, `BACKUP TO "/x"`} {
			fails(t, s, q, "locked to agent")
		}
		fails(t, s, `USE AGENT bob`, "locked")
	}
	// Revoking ends sessions that are open, and their transactions.
	do(t, a, `BEGIN; REMEMBER lost.a = 1`)
	done := make(chan string)
	go func() { rs, err := e.s.Exec(`REVOKE TOKENS FOR app`); done <- text(rs) + fmt.Sprint(err) }()
	do(t, a, `COMMIT`)
	if out := <-done; !strings.Contains(out, "revoked 2 tokens") {
		t.Fatal(out)
	}
	fails(t, a, `RECALL *`, "refused")
	fails(t, a2, `HELP`, "refused")
	do(t, b, `RECALL *`)
	if _, err := e.db.Login(app); err == nil {
		t.Fatal("a revoked token still works")
	}
	// Nothing stored gives a token away.
	e.db.eng.View(func(tx *engine.Tx) error {
		names, _ := tx.Collections()
		for _, n := range names {
			c, _ := tx.Collection(n)
			c.Scan(nil, nil, func(k, v []byte) error {
				if strings.Contains(string(k)+string(v), bot[6:20]) {
					t.Errorf("token is stored in %s", n)
				}
				return nil
			})
		}
		return nil
	})
}

func TestStatementLimit(t *testing.T) {
	e := setup(t) // the clock moves a second at each look
	e.has(`REGISTER AGENT bot; LIMIT AGENT bot TO 5 STATEMENTS PER MINUTE, 9 SECONDS`, "limited to 5 statements per minute, 9 seconds")
	e.has(`INSPECT AGENTS`, "5 statements per minute, 9 seconds")
	a, b := e.session("bot", true), e.session("bot", true)
	n := 0
	for i := range 20 { // two sessions share one allowance
		s := []*Session{a, b}[i%2]
		if _, err := s.Exec(`RECALL *`); err == nil {
			n++
		} else {
			contains(t, "", err.Error(), []string{"limit of 5 statements per minute; try again in"})
		}
	}
	if n < 5 || n > 9 {
		t.Fatalf("%d statements were allowed", n)
	}
	e.now = e.now.Add(time.Hour)
	do(t, a, strings.Repeat(`RECALL *;`, 5)) // no more than one minute's worth is saved up
	fails(t, a, strings.Repeat(`RECALL *;`, 5), "try again")
	e.now = e.now.Add(time.Hour)
	do(t, a, `BEGIN; REMEMBER x.a = 1; REMEMBER x.b = 1; REMEMBER x.c = 1; REMEMBER x.d = 1`)
	do(t, a, `COMMIT`) // never refused, or work would be lost
	for range 50 {
		do(t, e.s, `RECALL x`) // others are not affected
	}
	// A limit counts only once committed.
	e.has(`BEGIN; LIMIT AGENT bot NONE; ROLLBACK; INSPECT AGENTS`, "5 statements")
	e.has(`BEGIN; LIMIT AGENT bot NONE; COMMIT`)
	do(t, a, strings.Repeat(`RECALL *;`, 100))
	// Someone who limits themselves can undo it.
	e.has(`LIMIT AGENT user TO 1 STATEMENTS PER MINUTE; RECALL *`)
	e.has(`LIMIT AGENT user NONE; RECALL *; RECALL *`)
	for _, q := range []string{`LIMIT AGENT bot TO 5`, `LIMIT AGENT bot TO 0 SECONDS`, `LIMIT AGENT bot TO 5 SECONDS, 6 SECONDS`, `LIMIT AGENT bot`} {
		e.fails(q, "expected")
	}
}

func TestTimeLimit(t *testing.T) {
	e := setup(t)
	e.has(`REGISTER AGENT bot; LIMIT AGENT bot TO 1 SECONDS; CREATE COLLECTION c WITH SCHEMA {id: INT PRIMARY KEY, n: INT}`)
	s := e.session("bot", true)
	do(t, s, `BEGIN; REMEMBER x.y = 1`)
	time.Sleep(1100 * time.Millisecond)
	fails(t, s, `REMEMBER x.z = 1`, "limited to 1 seconds", "rolled back")
	e.has(`RECALL *`, "0 claims")
	do(t, s, `REMEMBER x.y = 1`)
	// Waiting for someone else's transaction is not the agent's fault.
	e.has(`BEGIN; REMEMBER slow.a = 1`)
	done := make(chan error)
	go func() { _, err := s.Exec(`REMEMBER x.w = 1`); done <- err }()
	time.Sleep(1200 * time.Millisecond)
	e.has(`COMMIT`)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBackupStatement(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, _ := db.Session("user", false)
	do(t, s, `REGISTER AGENT bot; REMEMBER x.y = 1`)
	rs, err := s.Exec(`CREATE TOKEN FOR bot`)
	if err != nil {
		t.Fatal(err)
	}
	_, want, _ := db.Identity()
	if a := rs[0].Rows[0][1].(string); !strings.Contains(a, want) {
		t.Fatal(a, want)
	}
	to := filepath.Join(t.TempDir(), "a", "copy")
	contains(t, "", do(t, s, `BACKUP TO "`+to+`"`), []string{"backed up to"})
	fails(t, s, `BACKUP TO "`+to+`"`, "not empty")
	fails(t, s, `BEGIN; BACKUP TO "`+to+`2"`, "inside BEGIN")
	copied, err := Open(to, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	if _, got, _ := copied.Identity(); got != want {
		t.Fatal("clients would not recognise the copy")
	}
	if _, err := copied.Login(rs[0].Rows[0][0].(string)); err != nil {
		t.Fatal(err)
	}
	c, _ := copied.Session("user", false)
	contains(t, "", do(t, c, `RECALL *; INSPECT DATABASE`), []string{"x.y = 1", "intact"})
}
