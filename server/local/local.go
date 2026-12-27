// Package local lets several processes on one computer share a database. One
// process opens it and serves sessions on a socket in the database directory; the
// others connect to that. Requests and replies are single lines of JSON.
//
// Access is controlled by file permissions: only the owner can connect. Clients
// choose which agent to act as, just as they could by opening the files.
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
}

// Server shares one open database.
type Server struct {
	// IdleTransaction is how long a client may leave a transaction open without
	// sending anything. It then loses the transaction, which would otherwise stop
	// everyone from writing.
	IdleTransaction time.Duration

	db   *aurex.DB
	l    *net.UnixListener
	path string

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]bool
	wg     sync.WaitGroup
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
	return &Server{IdleTransaction: 30 * time.Second, db: db, l: l, path: path, conns: map[net.Conn]bool{}}, nil
}

// Serve accepts clients until Close.
func (s *Server) Serve() error {
	for {
		c, err := s.l.Accept()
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
		s.conns[c] = true
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			s.client(c)
			s.mu.Lock()
			delete(s.conns, c)
			s.mu.Unlock()
		}()
	}
}

// Close disconnects everyone, rolling back their open transactions, and returns
// when running statements have finished. It does not close the database.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	err := errors.Join(s.l.Close(), os.Remove(s.path))
	s.wg.Wait()
	return err
}

func (s *Server) client(c net.Conn) {
	gone := make(chan struct{})
	defer close(gone)
	defer c.Close()
	lines := make(chan job)
	go func() {
		defer close(lines)
		stop := func() {} // for the latest request
		in := bufio.NewScanner(c)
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
	enc := json.NewEncoder(c)

	var h hello
	first, ok := <-lines
	if !ok {
		return
	}
	first.done()
	if err := json.Unmarshal(first.line, &h); err != nil {
		enc.Encode(reply{Error: "invalid request"})
		return
	}
	ses, err := s.db.Session(h.Agent, h.Locked)
	if err != nil {
		enc.Encode(reply{Error: err.Error()})
		return
	}
	defer ses.Close()
	send := func(rs []*aurex.Result, err error) bool {
		r := reply{Results: rs, Agent: ses.Agent(), Branch: ses.Branch(), InTransaction: ses.InTransaction()}
		if err != nil {
			r.Error = err.Error()
		}
		return enc.Encode(r) == nil
	}
	if !send(nil, nil) {
		return
	}
	expired := false
	for {
		var idle <-chan time.Time
		if ses.InTransaction() {
			idle = time.After(s.IdleTransaction)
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
				err = fmt.Errorf("the transaction was rolled back after %v without activity; these statements were not run", s.IdleTransaction)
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

// ErrNoServer means that no server is running for the database.
var ErrNoServer = errors.New("no server is running")

// Dial starts a session on the server for the database in dir.
func Dial(dir, agent string, locked bool) (*Client, error) {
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
	k := &Client{c: c, r: json.NewDecoder(c)}
	k.r.UseNumber() // keeps large integers exact
	if _, err := k.send(hello{agent, locked}); err != nil {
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
		return nil, fmt.Errorf("lost the connection to the server, so these statements may or may not have been saved: %w", err)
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

func (k *Client) Agent() string       { k.mu.Lock(); defer k.mu.Unlock(); return k.last.Agent }
func (k *Client) Branch() string      { k.mu.Lock(); defer k.mu.Unlock(); return k.last.Branch }
func (k *Client) InTransaction() bool { k.mu.Lock(); defer k.mu.Unlock(); return k.last.InTransaction }

// Close ends the session, rolling back any open transaction.
func (k *Client) Close() { k.c.Close() }
