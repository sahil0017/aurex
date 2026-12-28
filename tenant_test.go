package aurex

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

func tenantOf(t *testing.T, db *DB, name string) *DB {
	t.Helper()
	d, err := db.Tenant(name)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func sessionOf(t *testing.T, db *DB, name string, locked bool) *Session {
	t.Helper()
	s, err := db.Session(name, locked)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTenants(t *testing.T) {
	fs := vfs.NewMem()
	open := func() *DB {
		db, err := Open("/db", Options{Engine: engine.Options{FS: fs}})
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open()
	root := sessionOf(t, db, "user", false)
	do(t, root, `CREATE TENANT acme; CREATE TENANT "Big Co"`)
	if f, err := db.eng.Format(); err != nil || f != 4 {
		t.Error("format", f, err)
	}
	fails(t, root, `CREATE TENANT acme`, "already exists")
	fails(t, root, `USE TENANT nobody`, "does not exist")
	fails(t, root, `BEGIN; USE TENANT acme`, "inside BEGIN")

	// The same names mean different things in each.
	acme, big := tenantOf(t, db, "acme"), tenantOf(t, db, "Big Co")
	if tenantOf(t, db, "acme") != acme {
		t.Error("opened twice")
	}
	a, b := sessionOf(t, acme, "user", false), sessionOf(t, big, "user", false)
	all := map[string]*Session{"root": root, "acme": a, "big": b}
	for n, s := range all {
		do(t, s, `CREATE COLLECTION things WITH SCHEMA { id: INT PRIMARY KEY, of: TEXT }; CREATE INDEX i ON things (of);
			INSERT INTO things { id: 1, of: "`+n+`" }; REMEMBER me.name = "`+n+`" DERIVED FROM things(1); CONNECT me TO `+n+` AS am;
			REGISTER AGENT bot; ASSIGN TASK "`+n+`" TO bot; BRANCH work; UPDATE things SET of = "`+n+` branch" ALL; USE BRANCH main`)
	}
	seen := func() {
		t.Helper()
		for n, s := range all {
			out := do(t, s, `FIND RECORDS IN things; SELECT of FROM things WHERE of >= 'a'; RECALL *; RECALL * MATCHING "root acme big"; TRACE FROM me; INSPECT TASKS; INSPECT BRANCHES;
				INSPECT COLLECTIONS; INSPECT AGENTS; INSPECT SOURCES; INSPECT ENTITIES; USE BRANCH work; FIND RECORDS IN things; USE BRANCH main; INSPECT DATABASE`)
			for other := range all {
				if strings.Contains(out, other) != (other == n) {
					t.Errorf("%s sees %s: %v\n%s", n, other, other != n, out)
				}
			}
			if !strings.Contains(out, n+" branch") {
				t.Error(n, "lost its branch")
			}
		}
	}
	seen()

	// A session of a tenant cannot leave it or act on others.
	for _, q := range []string{`USE TENANT "Big Co"`, `USE TENANT NONE`} {
		fails(t, a, q, "belongs to tenant acme")
	}
	for _, q := range []string{`CREATE TENANT x`, `DROP TENANT "Big Co"`, `LIMIT TENANT acme NONE`, `INSPECT TENANTS`, `BACKUP TO "/copy"`} {
		fails(t, a, q, "outside any tenant")
	}
	if err := acme.CopyTo("/copy", nil); err == nil {
		t.Error("copied everything")
	}
	bot := sessionOf(t, db, "bot", true)
	for _, q := range []string{`CREATE TENANT x`, `DROP TENANT acme`, `USE TENANT acme`, `INSPECT TENANTS`, `LIMIT TENANT acme NONE`} {
		fails(t, bot, q, "locked")
	}
	do(t, root, `REVOKE ALL FROM bot; USE AGENT bot`)
	for _, q := range []string{`CREATE TENANT x`, `USE TENANT acme`, `INSPECT TENANTS`} {
		fails(t, root, q, "bot")
	}
	do(t, root, `USE AGENT user; GRANT ALL TO bot`)

	// What restrains an agent does so only in its tenant.
	do(t, a, `REVOKE ALL FROM bot`)
	fails(t, sessionOf(t, acme, "bot", true), `FIND RECORDS IN things`, "permission")
	do(t, sessionOf(t, big, "bot", true), `FIND RECORDS IN things`)
	do(t, bot, `FIND RECORDS IN things`)
	do(t, a, `GRANT ALL TO bot`)

	// The owner goes in and out, and comes back to where it was.
	do(t, root, `USE BRANCH work`)
	contains(t, "", do(t, root, `USE TENANT acme; FIND RECORDS IN things; USE TENANT "Big Co"; FIND RECORDS IN things`), []string{"1 acme", "1 big", "!root"})
	if root.Tenant() != "Big Co" || root.Branch() != "main" {
		t.Error(root.Tenant(), root.Branch())
	}
	contains(t, "", do(t, root, `USE TENANT NONE; FIND RECORDS IN things; USE BRANCH main`), []string{"root branch"})

	// Tokens lead to the tenant they were made in.
	token := func(s *Session) (string, string) {
		rs, err := s.Exec(`CREATE TOKEN FOR bot`)
		if err != nil {
			t.Fatal(err)
		}
		return rs[0].Rows[0][0].(string), rs[0].Rows[0][1].(string)
	}
	ta, at := token(a)
	tr, _ := token(root)
	if _, print, err := db.Identity(); err != nil || !strings.HasSuffix(at, print) {
		t.Error("the address has another certificate", err)
	}
	if _, print, err := acme.Identity(); err != nil || !strings.HasSuffix(at, print) {
		t.Error("a tenant has another certificate", err)
	}
	in, err := db.Login(ta)
	if err != nil || in.Tenant() != "acme" || in.Agent() != "bot" {
		t.Fatal(err)
	}
	contains(t, "", do(t, in, `FIND RECORDS IN things`), []string{"1 acme"})
	fails(t, in, `USE TENANT NONE`, "belongs to")
	if s, err := db.Login(tr); err != nil || s.Tenant() != "" {
		t.Error(err)
	}
	_, secret, _ := strings.Cut(ta, ".")
	for _, x := range []string{"aurex_" + secret, "aurex_" + big.id() + "." + secret, "aurex_zzz." + secret, "aurex_." + secret, strings.Replace(tr, "_", "_"+acme.id()+".", 1), ""} {
		if _, err := db.Login(x); !errors.Is(err, agent.ErrLogin) {
			t.Errorf("%q: %v", x, err)
		}
	}

	// A rollback leaves no tenant, and one is made or not made as a whole.
	do(t, root, `BEGIN; CREATE TENANT brief; ROLLBACK`)
	if _, err := db.Tenant("brief"); err == nil {
		t.Error("it exists")
	}
	do(t, root, `BEGIN CONCURRENT; CREATE TENANT brief; COMMIT; USE TENANT brief; REMEMBER a.b = 1; USE TENANT NONE`)

	// Everything is there after reopening and compacting.
	seen()
	for _, s := range all {
		s.Close()
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Compact("/db", Options{Engine: engine.Options{FS: fs}}); err != nil {
		t.Fatal(err)
	}
	db = open()
	all = map[string]*Session{"root": sessionOf(t, db, "user", false), "acme": sessionOf(t, tenantOf(t, db, "acme"), "user", false), "big": sessionOf(t, tenantOf(t, db, "Big Co"), "user", false)}
	seen()
	if s, err := db.Login(ta); err != nil || s.Tenant() != "acme" {
		t.Error(err)
	}

	// Dropping one ends its sessions, also for a later tenant of the same name.
	root, a = all["root"], all["acme"]
	inside, guest := sessionOf(t, db, "user", false), all["acme"]
	do(t, inside, `USE TENANT acme`)
	do(t, a, `BEGIN CONCURRENT; REMEMBER late.x = 1`)
	do(t, root, `DROP TENANT acme; CREATE TENANT acme`)
	fails(t, guest, `COMMIT`, "tenant acme was dropped")
	fails(t, guest, `RECALL *`, "tenant acme was dropped")
	fails(t, inside, `RECALL *`, "now outside")
	contains(t, "", do(t, inside, `FIND RECORDS IN things; USE TENANT acme; RECALL *; INSPECT COLLECTIONS`), []string{"1 root", "!acme.", "!things", "0 claims"})
	if _, err := db.Login(ta); !errors.Is(err, agent.ErrLogin) {
		t.Error("an old token works:", err)
	}
	delete(all, "acme")
	seen()
	for _, s := range []string{"acme", "Big Co", "brief"} {
		do(t, root, `DROP TENANT "`+s+`"`)
	}
	contains(t, "", do(t, root, `INSPECT TENANTS; INSPECT DATABASE`), []string{"0 tenants", "intact"})
	if err := db.eng.View(func(tx *engine.Tx) error {
		c, err := tx.Check()
		n, _ := tx.Collections()
		if c.Collections != len(n) {
			t.Error("collections were left behind")
		}
		return err
	}); err != nil {
		t.Error(err)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}
}

// Tenants come and go while others use them.
func TestTenantsAtOnce(t *testing.T) {
	db, err := Open("/db", Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	do(t, sessionOf(t, db, "user", false), `CREATE TENANT stays; REGISTER AGENT bot`)
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			s := sessionOf(t, db, "user", false)
			name := fmt.Sprint("t", g)
			for range 15 {
				do(t, s, `CREATE TENANT `+name+`; LIMIT TENANT `+name+` TO 50 MB; USE TENANT `+name+`; REMEMBER a.b = "`+name+`"`)
				guest := sessionOf(t, tenantOf(t, db, name), "user", false)
				done := make(chan bool)
				go func() { // until the tenant is dropped under it
					defer close(done)
					for {
						if _, err := guest.Exec(`REMEMBER c.d HAS "` + name + `"; RECALL *`); err != nil {
							return
						}
					}
				}()
				out := do(t, s, `RECALL a; USE TENANT NONE; DROP TENANT `+name)
				if !strings.Contains(out, name) {
					t.Error(out)
				}
				<-done
				fails(t, guest, `RECALL *`, "was dropped")
			}
		})
		wg.Go(func() {
			s := sessionOf(t, tenantOf(t, db, "stays"), "user", false)
			for i := range 60 {
				do(t, s, fmt.Sprintf(`REMEMBER s%d.a = %d; RECALL s%[1]d; INSPECT TASKS`, g, i))
			}
		})
	}
	// Each change to what an agent may do holds once it is made, whoever else makes changes.
	for range 40 {
		s := sessionOf(t, db, "user", false)
		do(t, s, `REVOKE ALL FROM bot`)
		fails(t, sessionOf(t, db, "bot", true), `RECALL *`, "permission")
		do(t, s, `GRANT ALL TO bot`)
		do(t, sessionOf(t, db, "bot", true), `RECALL *`)
	}
	wg.Wait()
	contains(t, "", do(t, sessionOf(t, db, "user", false), `INSPECT TENANTS; INSPECT DATABASE`), []string{"1 tenant", "intact"})
	if err := db.Close(); err != nil {
		t.Error(err)
	}
}

func TestTenantLimits(t *testing.T) {
	e := setup(t)
	e.db.now = time.Now // which many can ask at once
	e.has(`CREATE TENANT small; CREATE TENANT free; LIMIT TENANT small TO 1 MB`, "limited to 1 MB")
	small, free := tenantOf(t, e.db, "small"), tenantOf(t, e.db, "free")
	s, f := sessionOf(t, small, "user", false), sessionOf(t, free, "user", false)
	make := `CREATE COLLECTION c WITH SCHEMA { id: INT PRIMARY KEY, x: TEXT }`
	do(t, s, make)
	do(t, f, make)
	add := func(s *Session, i int) error {
		_, err := s.Exec(fmt.Sprintf(`INSERT INTO c { id: %d, x: "%s" }`, i, strings.Repeat("x", 5000)))
		return err
	}
	// used compares what is counted with the pages that dropping the tenant frees.
	used := func(db *DB) (counted, real int64) {
		tx, err := e.db.eng.Begin(true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := tx.Within(db.id(), func() (err error) { counted, err = agent.Used(tx); return err }); err != nil {
			t.Fatal(err)
		}
		if err := tx.DropSpace(db.id()); err != nil {
			t.Fatal(err)
		}
		g, err := tx.Grown()
		if err != nil {
			t.Fatal(err)
		}
		return counted, -g
	}
	n := 0
	for ; n < 1000; n++ {
		if err := add(s, n); err != nil {
			if !strings.Contains(err.Error(), "tenant small has reached its limit of 1 MB") {
				t.Fatal(err)
			}
			break
		}
	}
	if n == 0 || n == 1000 {
		t.Fatal("stopped after", n)
	}
	t.Log("records that fit:", n)
	do(t, s, `FIND COUNT(*) IN c`)
	fails(t, s, fmt.Sprintf(`BEGIN; REMOVE FROM c WHERE id = 0; INSERT INTO c { id: 2000, x: "%s" }`, strings.Repeat("x", 60000)), "limit")
	for i := 0; i < 2*n; i++ { // the other tenant is not held back
		if err := add(f, i); err != nil {
			t.Fatal(err)
		}
	}
	do(t, s, fmt.Sprintf(`BEGIN; REMOVE FROM c WHERE id < %d; COMMIT`, n/2))
	if err := add(s, 3000); err != nil {
		t.Error("full after removing:", err)
	}
	// Many at once are still counted right.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			w := sessionOf(t, free, "user", false)
			for i := range 20 {
				if err := add(w, 10000+100*g+i); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	do(t, f, `BEGIN CONCURRENT; INSERT INTO c { id: 9999, x: "" }; ROLLBACK; REMOVE FROM c WHERE id < 50; DROP COLLECTION c`)
	do(t, f, make)
	add(f, 1)
	for _, db := range []*DB{small, free} {
		if counted, real := used(db); counted < real-8192 || counted > real+8192 {
			t.Errorf("counted %d, but it is %d", counted, real)
		}
	}
	e.has(`INSPECT TENANTS`, "small", "1 MB", "free", "2 tenants")

	e.has(`LIMIT TENANT small TO 3 STATEMENTS PER MINUTE, 2 GB`, "3 statements per minute, 2 GB")
	other := sessionOf(t, small, "user", false)
	var err error
	for i := 0; i < 6 && err == nil; i++ {
		_, err = []*Session{s, other}[i%2].Exec(`RECALL a`)
	}
	if err == nil || !strings.Contains(err.Error(), "tenant small has reached its limit of 3 statements per minute") {
		t.Error(err)
	}
	do(t, f, `RECALL a; RECALL a; RECALL a; RECALL a; RECALL a; RECALL a; RECALL a`)
	e.has(`LIMIT TENANT small TO 1 SECONDS`, "1 seconds")
	do(t, s, `BEGIN`)
	time.Sleep(1100 * time.Millisecond)
	fails(t, s, `RECALL a`, "tenant small is limited to 1 seconds")
	e.has(`LIMIT TENANT small NONE`, "no limits")
	do(t, s, `RECALL a; RECALL a; RECALL a; RECALL a; RECALL a`)
}
