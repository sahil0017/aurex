// Package web serves a page for using a database in a browser, and what the page needs.
//
// It speaks plain HTTP, so it answers only to names of the computer it runs on, such as
// localhost: a token is never asked for where others on the network could read it. That
// also keeps other sites from reaching it by giving their own name this address.
//
// People log in with a token from CREATE TOKEN and get a key that the page sends with
// each request. It is not a cookie, since browsers send those of localhost to every
// program on the computer that serves pages, and along with requests from other sites.
package web

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/query/aql"
)

//go:embed page
var files embed.FS

const (
	maxLogin   = 4 << 10
	maxRequest = 16 << 20
	maxRows    = 10_000 // sent for each result, since a browser cannot show millions
	maxTabs    = 32     // for each login

	// exact is the largest integer up to which JavaScript has every one.
	exact = 1<<53 - 1
)

// Server serves the page for one open database.
type Server struct {
	// IdleTransaction is how long a page may leave a transaction open that keeps others
	// from writing, without sending anything. Other transactions get 20 times as long.
	IdleTransaction time.Duration
	// IdleLogin is how long a login lasts without being used.
	IdleLogin time.Duration

	db   *aurex.DB
	l    net.Listener
	http *http.Server

	mu     sync.Mutex
	logins map[string]*login
}

// login is one person's, with a session for each page they have open.
type login struct {
	token string
	used  time.Time
	tabs  map[string]*tab
}

type tab struct {
	used time.Time // guarded by Server.mu

	mu      sync.Mutex // held while statements run
	ses     *aurex.Session
	timer   *time.Timer // ends an idle transaction
	turn    int         // counts requests, so that a late timer does nothing
	expired bool
}

// Listen starts listening at an address such as ":7879". Call Serve next.
func Listen(db *aurex.DB, address string) (*Server, error) {
	l, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	s := &Server{IdleTransaction: 30 * time.Second, IdleLogin: 12 * time.Hour, db: db, l: l, logins: map[string]*login{}}
	page, err := fs.Sub(files, "page")
	if err != nil {
		return nil, errors.Join(err, l.Close())
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(page))
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("POST /api/run", s.run)
	s.http = &http.Server{Handler: guard(mux), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	return s, nil
}

// Addr is where the server listens.
func (s *Server) Addr() net.Addr { return s.l.Addr() }

// Serve answers requests until Close.
func (s *Server) Serve() error {
	if err := s.http.Serve(s.l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Close stops running statements, rolls back open transactions and logs everyone out. It
// does not close the database.
func (s *Server) Close() error {
	err := errors.Join(s.http.Close(), ignoreClosed(s.l.Close())) // which also ends the context of each request
	s.mu.Lock()
	all := s.logins
	s.logins = nil
	s.mu.Unlock()
	for _, in := range all {
		in.close()
	}
	return err
}

func ignoreClosed(err error) error {
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func (in *login) close() {
	for _, t := range in.tabs {
		t.close()
	}
}

func (t *tab) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.turn++
	if t.timer != nil {
		t.timer.Stop()
	}
	if t.ses != nil {
		t.ses.Close()
	}
}

// guard refuses requests that did not come for this computer by name, and tells the
// browser to let the page do nothing but talk to this server.
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-cache")
		if !here(r.Host) {
			http.Error(w, "AUREX's web page only answers on the computer it runs on: open it as http://localhost with its port. To reach it from elsewhere, use an SSH tunnel.", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				http.Error(w, "requests from other sites are refused", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// here reports whether a Host header names the computer itself.
func here(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

type reply struct {
	Results       []result `json:"results"`
	Error         string   `json:"error,omitempty"`
	Agent         string   `json:"agent,omitempty"`
	Branch        string   `json:"branch,omitempty"`
	Tenant        string   `json:"tenant,omitempty"`
	InTransaction bool     `json:"inTransaction,omitempty"`
}

type result struct {
	*aurex.Result
	Total int `json:"total,omitempty"` // rows, if not all were sent
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // fails only if the page has gone
}

func refuse(w http.ResponseWriter, status int, why string) { answer(w, status, reply{Error: why}) }

// read parses the body of a request, or refuses it.
func read(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v); err != nil {
		var long *http.MaxBytesError
		if errors.As(err, &long) {
			refuse(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("this is longer than %d MB; use aurex-cli for it", limit>>20))
		} else {
			refuse(w, http.StatusBadRequest, "invalid request: "+err.Error())
		}
		return false
	}
	return true
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var q struct{ Token string }
	if !read(w, r, maxLogin, &q) {
		return
	}
	name, token := "", strings.TrimSpace(q.Token)
	if u, err := url.Parse(token); err == nil && u.Scheme == "aurex" { // the whole address
		token = u.User.Username()
		if after, ok := u.User.Password(); ok {
			name, token = token, after
		}
	}
	ses, err := s.db.Login(token)
	if err == nil && name != "" && name != ses.Agent() {
		ses.Close()
		err = agent.ErrLogin
	}
	if err != nil {
		refuse(w, http.StatusUnauthorized, err.Error())
		return
	}
	defer ses.Close()
	key, now := rand.Text(), time.Now()
	s.mu.Lock()
	open := s.logins != nil
	var old []*login
	if open {
		for k, in := range s.logins {
			if now.Sub(in.used) > s.IdleLogin {
				delete(s.logins, k)
				old = append(old, in)
			}
		}
		s.logins[key] = &login{token: token, used: now, tabs: map[string]*tab{}}
	}
	s.mu.Unlock()
	for _, in := range old {
		in.close()
	}
	if !open {
		refuse(w, http.StatusServiceUnavailable, "the server is stopping")
		return
	}
	answer(w, http.StatusOK, struct {
		Key   string `json:"key"`
		Agent string `json:"agent"`
	}{key, ses.Agent()})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("X-Aurex-Key")
	s.mu.Lock()
	in := s.logins[key]
	delete(s.logins, key)
	s.mu.Unlock()
	if in != nil {
		in.close()
	}
	answer(w, http.StatusOK, reply{})
}

// find returns the tab a request is from, or nil if its login is over.
func (s *Server) find(r *http.Request) (*tab, string) {
	name, now := r.Header.Get("X-Aurex-Tab"), time.Now()
	s.mu.Lock()
	in := s.logins[r.Header.Get("X-Aurex-Key")]
	if in == nil || now.Sub(in.used) > s.IdleLogin {
		s.mu.Unlock()
		return nil, ""
	}
	in.used = now
	t := in.tabs[name]
	var oldest *tab
	if t == nil {
		t = &tab{}
		if len(in.tabs) >= maxTabs {
			var which string
			for k, x := range in.tabs {
				if oldest == nil || x.used.Before(oldest.used) {
					which, oldest = k, x
				}
			}
			delete(in.tabs, which)
		}
		in.tabs[name] = t
	}
	t.used = now
	s.mu.Unlock()
	if oldest != nil {
		oldest.close()
	}
	return t, in.token
}

type request struct {
	AQL  string
	Args aql.Args
	Max  int // rows to send for each result

	// Where the page believes it is, in case its session is gone, as after a restart.
	Branch        string
	InTransaction bool
}

const lost = "the transaction was rolled back; these statements were not run"

func (s *Server) run(w http.ResponseWriter, r *http.Request) {
	t, token := s.find(r)
	if t == nil {
		refuse(w, http.StatusUnauthorized, "log in again")
		return
	}
	var q request
	if !read(w, r, maxRequest, &q) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rs, err := t.exec(r.Context(), s, token, q)
	if t.ses == nil || errors.Is(err, agent.ErrLogin) { // the token has been revoked
		refuse(w, http.StatusUnauthorized, err.Error())
		return
	}
	out := reply{Results: trim(rs, q.Max), Agent: t.ses.Agent(), Branch: t.ses.Branch(), Tenant: t.ses.Tenant(), InTransaction: t.ses.InTransaction()}
	if err != nil {
		out.Error = err.Error()
	}
	answer(w, http.StatusOK, out)
}

// exec runs statements in the tab's session, which it starts if there is none.
func (t *tab) exec(ctx context.Context, s *Server, token string, q request) ([]*aurex.Result, error) {
	t.turn++
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	fresh := t.ses == nil
	if fresh {
		ses, err := s.db.Login(token)
		if err != nil {
			return nil, err
		}
		t.ses = ses
		if q.Branch != "" && q.Branch != ses.Branch() {
			// Without this, what is meant for a branch would be written to main.
			if _, err := ses.Exec("USE BRANCH " + aql.Quote(q.Branch)); err != nil {
				return nil, fmt.Errorf("you were on branch %s, and are now on %s; nothing was run: %w", q.Branch, ses.Branch(), err)
			}
		}
	}
	if t.expired || q.InTransaction && fresh {
		t.expired = false
		return nil, errors.New(lost)
	}
	rs, err := t.ses.ExecContext(ctx, q.AQL, q.Args)
	if t.ses.InTransaction() {
		limit := s.IdleTransaction
		if !t.ses.Blocking() {
			limit *= 20
		}
		turn := t.turn
		t.timer = time.AfterFunc(limit, func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.turn == turn {
				t.ses.Close() // rolls back; the session can still be used
				t.expired = true
			}
		})
	}
	return rs, err
}

// trim leaves out rows beyond most, and writes integers as text that JavaScript would round.
func trim(rs []*aurex.Result, most int) []result {
	if most <= 0 || most > maxRows {
		most = maxRows
	}
	out := make([]result, len(rs))
	for i, r := range rs {
		c := *r
		if len(r.Rows) > most {
			out[i].Total, c.Rows = len(r.Rows), r.Rows[:most]
		}
		for _, row := range c.Rows {
			for j, v := range row {
				if n, ok := v.(int64); ok && (n > exact || n < -exact) {
					row[j] = fmt.Sprint(n)
				}
			}
		}
		out[i].Result = &c
	}
	return out
}
