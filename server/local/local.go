// Package local lets several processes share a database. One process opens it and
// serves sessions on a socket in the database directory, and on a network if asked; the
// others connect to that. Requests and replies are single lines of JSON.
//
// The socket is controlled by file permissions: only the owner can connect. Clients
// choose which agent to act as, just as they could by opening the files. On a network
// they must log in: see ListenNetwork.
package local

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/query/aql"
)

const (
	maxRequest = 64 << 20
	maxPath    = 103 // the shortest limit on socket paths, on macOS
)

// Path is where the server for a database listens.
func Path(dir string) string { return filepath.Join(dir, "aurex.sock") }

type hello struct {
	Agent  string
	Locked bool
	Tenant string `json:",omitempty"`
	Token  string `json:",omitempty"` // on a network, in place of the others
	Follow bool   `json:",omitempty"` // to keep a copy, instead of a session

	// Another database can log in with a token from CREATE TOKEN TO HOST TENANTS. It then
	// either asks for something, or starts a session as Agent in a Tenant that is here for it.
	// Servers are where it found this one.
	Host    *aurex.HostCall `json:",omitempty"`
	Servers string          `json:",omitempty"`
	Hops    int             `json:",omitempty"` // how often this was passed on

	Cluster *clusterCall `json:",omitempty"` // from another server of a cluster, instead of the rest
}

func parseHello(line []byte) (h hello, err error) {
	if json.Unmarshal(line, &h) != nil {
		err = errors.New("invalid request")
	}
	return h, err
}

type request struct {
	AQL  string
	Args aql.Args `json:",omitempty"`
	// Stop, sent while a request is being run, stops it. It has no reply of its own.
	Stop bool `json:",omitempty"`
}

type job struct {
	line []byte
	ctx  context.Context
	done context.CancelFunc
}

var stopLine = []byte(`"Stop"`)

type reply struct {
	Results       []*aurex.Result
	Error         string
	Agent, Branch string
	InTransaction bool
	Blocking      bool   // others who want to write wait for the transaction
	Tenant        string `json:",omitempty"`
	Follow        bool   `json:",omitempty"` // what follows is for a copy
	Copy          bool   `json:",omitempty"` // the database can only be read here

	Host    *hostReply    `json:",omitempty"`
	Cluster *clusterReply `json:",omitempty"`
}

func (r reply) to(w io.Writer) bool { return json.NewEncoder(w).Encode(r) == nil }

// patience is how many times longer a transaction that nobody waits for may be idle.
const patience = 20

// Server shares one open database.
type Server struct {
	// IdleTransaction is how long a client may leave a transaction open without
	// sending anything. It then loses the transaction, which would otherwise stop
	// everyone from writing.
	IdleTransaction time.Duration

	open context.Context // until Close
	shut context.CancelFunc
	db   *aurex.DB
	l    *net.UnixListener
	path string

	network   net.Listener  // or nil
	strangers chan struct{} // holds a token for each client logging in

	mu       sync.Mutex
	closed   bool
	finished chan struct{} // closed at the end of Close
	conns    map[net.Conn]bool
	wg       sync.WaitGroup
	unused   *time.Timer // or nil; runs while there are no clients
	idle     time.Duration
}

// Listen creates the socket. The caller must have the database open: its lock
// proves that any existing socket was left behind by a process that has gone.
func Listen(db *aurex.DB, dir string) (*Server, error) {
	path := Path(dir)
	tmp := path + ".new"
	if len(tmp) > maxPath {
		return nil, fmt.Errorf("the path %s is too long for a socket; use a shorter or relative database path", path)
	}
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: tmp, Net: "unix"})
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(false)
	// Restrict it before giving it the name that clients look for.
	if err = os.Chmod(tmp, 0o600); err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		return nil, errors.Join(err, l.Close(), os.Remove(tmp))
	}
	UseShards(db)
	open, shut := context.WithCancel(context.Background())
	return &Server{open: open, shut: shut, IdleTransaction: 30 * time.Second, db: db, l: l, path: path, finished: make(chan struct{}), conns: map[net.Conn]bool{}}, nil
}

// Serve accepts clients until Close.
func (s *Server) Serve() error {
	if s.network == nil {
		return s.accept(s.l, s.client)
	}
	done := make(chan error, 2)
	go func() { done <- s.accept(s.l, s.client) }()
	go func() { done <- s.accept(s.network, s.remote) }()
	err := <-done
	if err != nil { // the other is still running
		return err
	}
	return <-done
}

func (s *Server) accept(l net.Listener, serve func(net.Conn)) error {
	for {
		c, err := l.Accept()
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			if err == nil {
				c.Close()
			}
			return nil
		}
		if err != nil {
			s.mu.Unlock()
			return err
		}
		s.begin(c)
		s.mu.Unlock()
		go func() {
			defer s.end(c)
			serve(c)
		}()
	}
}

// begin and end count a client. The lock must be held for begin.
func (s *Server) begin(c net.Conn) {
	s.conns[c] = true
	if s.unused != nil {
		s.unused.Stop()
	}
	s.wg.Add(1)
}

func (s *Server) end(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	if s.unused != nil && len(s.conns) == 0 {
		s.unused.Reset(s.idle)
	}
	s.mu.Unlock()
	s.wg.Done()
}

// enter serves a client that connected elsewhere. It reports false if the server is closed.
func (s *Server) enter(c net.Conn, serve func()) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false
	}
	s.begin(c)
	s.mu.Unlock()
	defer s.end(c)
	serve()
	return true
}

// CloseUnused closes the server once it has had no clients for a time. Call it before Serve,
// which then returns.
func (s *Server) CloseUnused(after time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.idle = after
	s.unused = time.AfterFunc(after, func() { s.close(true) })
}

// Close disconnects everyone, rolling back their open transactions, and returns
// when running statements have finished. It does not close the database.
func (s *Server) Close() error { return s.close(false) }

func (s *Server) close(ifUnused bool) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		// The caller may close the database next. Another server could then put its socket
		// where this one is about to remove its own.
		<-s.finished
		return nil
	}
	if ifUnused && len(s.conns) > 0 { // one came as the time ran out
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.shut()
	defer close(s.finished)
	if s.unused != nil {
		s.unused.Stop()
	}
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	err := errors.Join(s.l.Close(), os.Remove(s.path))
	if s.network != nil {
		err = errors.Join(err, s.network.Close())
	}
	s.wg.Wait()
	return err
}

func (s *Server) client(c net.Conn) {
	defer c.Close()
	in := bufio.NewReader(c)
	line, err := in.ReadBytes('\n')
	if err != nil {
		return
	}
	h, err := parseHello(line)
	if err == nil && h.Follow { // whoever has the socket can read the files anyway
		s.feed(c, in, "this computer", nil)
		return
	}
	var ses *aurex.Session
	if err == nil {
		db := s.db
		if h.Tenant != "" {
			db, err = db.Tenant(h.Tenant)
		}
		if err == nil {
			ses, err = db.Session(h.Agent, h.Locked)
		}
	}
	if e := (*aurex.Elsewhere)(nil); errors.As(err, &e) {
		h.Token = "" // a client here logs in by being here
		s.relay(c, in, h, e)
		return
	}
	if err != nil {
		reply{Error: err.Error()}.to(c)
		return
	}
	s.session(c, in, ses)
}

// session answers a client that has said who it is.
func (s *Server) session(c net.Conn, from io.Reader, ses *aurex.Session) {
	defer ses.Close()
	gone := make(chan struct{})
	defer close(gone)
	lines := make(chan job)
	go func() {
		defer close(lines)
		stop := func() {} // for the latest request
		in := bufio.NewScanner(from)
		in.Buffer(nil, maxRequest)
		for in.Scan() {
			if b := in.Bytes(); len(b) < 100 && bytes.Contains(b, stopLine) {
				var q request
				if json.Unmarshal(b, &q) == nil && q.Stop {
					stop()
					continue
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			stop = cancel
			select {
			case lines <- job{append([]byte(nil), in.Bytes()...), ctx, cancel}:
			case <-gone:
				cancel()
				return
			}
		}
	}()
	send := func(rs []*aurex.Result, err error) bool {
		r := reply{Results: rs, Agent: ses.Agent(), Branch: ses.Branch(), InTransaction: ses.InTransaction(), Blocking: ses.Blocking(), Tenant: ses.Tenant(), Copy: s.db.IsCopy()}
		if err != nil {
			r.Error = err.Error()
		}
		return r.to(c)
	}
	if !send(nil, nil) {
		return
	}
	expired := false
	var limit time.Duration
	for {
		var idle <-chan time.Time
		if ses.InTransaction() {
			if limit = s.IdleTransaction; !ses.Blocking() {
				limit *= patience
			}
			idle = time.After(limit)
		}
		select {
		case <-idle:
			ses.Close() // rolls back; the session can still be used
			expired = true
		case j, ok := <-lines:
			if !ok {
				return
			}
			var q request
			var rs []*aurex.Result
			err := json.Unmarshal(j.line, &q)
			switch {
			case err != nil:
				err = fmt.Errorf("invalid request: %w", err)
			case expired:
				// Later statements were meant for the transaction, so run none.
				expired = false
				err = fmt.Errorf("the transaction was rolled back after %v without activity; these statements were not run", limit)
			default:
				rs, err = ses.ExecContext(j.ctx, q.AQL, q.Args)
			}
			j.done()
			if !send(rs, err) {
				return
			}
		}
	}
}

// Client is a session on a server.
type Client struct {
	mu   sync.Mutex
	c    net.Conn
	r    *json.Decoder
	last reply
	err  error // set once the connection is unusable
}

var errLost = errors.New("lost the connection to the server, so these statements may or may not have been saved")

// ErrNoServer means that no server is running for the database.
var ErrNoServer = errors.New("no server is running")

// Dial starts a session on the server for the database in dir.
func Dial(dir, agent string, locked bool) (*Client, error) {
	return DialTenant(dir, "", agent, locked)
}

// DialTenant is Dial for a session within a tenant, or outside any if it is empty.
func DialTenant(dir, tenant, agent string, locked bool) (*Client, error) {
	if len(Path(dir)) > maxPath {
		return nil, ErrNoServer
	}
	c, err := net.Dial("unix", Path(dir))
	if errors.Is(err, os.ErrPermission) {
		return nil, err
	}
	if err != nil { // no socket, or one left by a server that was killed
		return nil, ErrNoServer
	}
	k, err := newClient(c, hello{Agent: agent, Locked: locked, Tenant: tenant})
	if errors.Is(err, errLost) { // it was stopping, and has run nothing
		return nil, ErrNoServer
	}
	if err == nil && k.Tenant() != tenant { // an earlier version, which knows no tenants
		k.Close()
		return nil, errors.New("the server is an earlier version, without tenants; restart it with this one")
	}
	return k, err
}

func newClient(c net.Conn, h hello) (*Client, error) {
	k := &Client{c: c, r: json.NewDecoder(c)}
	k.r.UseNumber() // keeps large integers exact
	if _, err := k.send(h); err != nil {
		c.Close()
		return nil, err
	}
	return k, nil
}

func (k *Client) send(v any) ([]*aurex.Result, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.err != nil {
		return nil, k.err
	}
	var r reply
	err := json.NewEncoder(k.c).Encode(v)
	if err == nil {
		err = k.r.Decode(&r)
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = errors.New("the server closed it")
		}
		k.err = errors.New("the connection to the server was lost earlier; start again")
		k.last.InTransaction = false
		return nil, fmt.Errorf("%w: %w", errLost, err)
	}
	k.last = r
	if r.Error != "" {
		return r.Results, errors.New(r.Error)
	}
	return r.Results, nil
}

// Exec is like aurex.Session.Exec.
func (k *Client) Exec(text string, args ...any) ([]*aurex.Result, error) {
	values, err := aql.NewArgs(args...)
	if err != nil {
		return nil, err
	}
	return k.send(request{AQL: text, Args: values})
}

// Pipe sends the requests in one stream and writes the replies to another, a line of JSON for
// each, until the requests end and are all answered. Use the client for nothing else.
func (k *Client) Pipe(requests io.Reader, replies io.Writer) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	from := bufio.NewReader(io.MultiReader(k.r.Buffered(), k.c))
	if _, err := from.ReadByte(); err != nil { // the end of the line that answered the login
		return err
	}
	ended := make(chan struct{})
	go func() {
		// If the server is gone, so are the replies.
		if _, err := io.Copy(k.c, requests); err == nil {
			close(ended)
			k.c.(interface{ CloseWrite() error }).CloseWrite()
		}
	}()
	_, err := io.Copy(replies, from)
	select {
	case <-ended:
		return err
	default:
		return errors.Join(errLost, err)
	}
}

func (k *Client) Agent() string       { k.mu.Lock(); defer k.mu.Unlock(); return k.last.Agent }
func (k *Client) Branch() string      { k.mu.Lock(); defer k.mu.Unlock(); return k.last.Branch }
func (k *Client) Tenant() string      { k.mu.Lock(); defer k.mu.Unlock(); return k.last.Tenant }
func (k *Client) InTransaction() bool { k.mu.Lock(); defer k.mu.Unlock(); return k.last.InTransaction }

// Close ends the session, rolling back any open transaction.
func (k *Client) Close() { k.c.Close() }
