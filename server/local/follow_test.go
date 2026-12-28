package local

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

// eventually waits for INSPECT COPIES to say something.
func eventually(t *testing.T, k *Client, want string) {
	t.Helper()
	out := ""
	for range 500 {
		if out = do(t, k, `INSPECT COPIES`); strings.Contains(out, want) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("got %s, want %s", out, want)
}

func TestFollow(t *testing.T) {
	dir, _, address := network(t)
	owner := dial(t, dir, "user", false)
	do(t, owner, `REMEMBER a.b = "before"; CREATE TENANT acme`)
	rs, err := owner.Exec(`CREATE TOKEN TO COPY`)
	if err != nil {
		t.Fatal(err)
	}
	app := address("user")
	at := app[strings.Index(app, "@"):]
	copier := "aurex://copy:" + rs[0].Rows[0][0].(string) + at

	// Each token is for one thing.
	_, err = DialNetwork(copier)
	wantErr(t, err, "refused")
	_, err = DialNetwork(strings.Replace(copier, "copy:", "", 1))
	wantErr(t, err, "refused")
	_, err = DialFollow(app)
	wantErr(t, err, "refused")
	if !errors.As(err, new(Refused)) {
		t.Errorf("%T", err)
	}
	locked := dial(t, dir, "user", true)
	_, err = locked.Exec(`CREATE TOKEN TO COPY`)
	wantErr(t, err, "locked")
	_, err = locked.Exec(`INSPECT COPIES`)
	wantErr(t, err, "locked")
	do(t, owner, `USE TENANT acme`)
	_, err = owner.Exec(`CREATE TOKEN TO COPY`)
	wantErr(t, err, "every tenant")
	do(t, owner, `USE TENANT NONE`)

	for name, source := range map[string]string{"network": copier, "socket": dir} {
		o := aurex.Options{Engine: engine.Options{FS: vfs.NewMem()}}
		f, err := DialFollow(source)
		if err != nil {
			t.Fatal(name, err)
		}
		c, err := aurex.OpenCopy("/copy", o)
		if err != nil {
			t.Fatal(err)
		}
		ended := make(chan error, 1)
		go func() { ended <- f.Into(c, nil) }()
		eventually(t, owner, "up to date")
		do(t, owner, `REMEMBER `+name+`.x = "during"`)
		eventually(t, owner, "up to date")
		if name == "network" { // the last change is the last it gets
			do(t, owner, `REVOKE TOKENS TO COPY`)
			do(t, owner, `REMEMBER network.y = "after"`)
		} else {
			f.Close()
		}
		if err := <-ended; !errors.Is(err, engine.ErrFeedLost) {
			t.Fatal(name, err)
		}
		f.Close()
		eventually(t, owner, "0 copies")
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if err := aurex.Promote("/copy", o); err != nil {
			t.Fatal(name, err)
		}
		db, err := aurex.Open("/copy", o)
		if err != nil {
			t.Fatal(name, err)
		}
		s, err := db.Session("user", false)
		if err != nil {
			t.Fatal(err)
		}
		rs, err := s.Exec(`INSPECT DATABASE; RECALL ` + name + `; RECALL a; REMEMBER a.c = 1`)
		if err != nil || len(rs[1].Rows) != 1 || len(rs[2].Rows) != 1 {
			t.Fatal(name, err, rs)
		}
		s.Close()
		if _, err := db.Login(strings.TrimPrefix(app[:strings.Index(app, "@")], "aurex://user:")); err != nil {
			t.Error("tokens do not work on the copy:", err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	_, err = DialFollow(copier)
	wantErr(t, err, "refused")
	do(t, owner, `REVOKE TOKENS FOR user`) // of which the copy's were not
}
