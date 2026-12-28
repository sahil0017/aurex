package local

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/core/engine"
)

// feed keeps a copy up to date until either side ends the connection.
func (s *Server) feed(c net.Conn, in *bufio.Reader, where string, allowed func() error) {
	to := patient{c}
	if s.db.IsCopy() {
		reply{Error: "this is itself a copy; follow the database that it follows"}.to(to)
		return
	}
	if !(reply{Follow: true}).to(to) {
		return
	}
	// Whatever ends it, the copy connects again and is told if it may not.
	s.db.Feed(in, to, where, allowed)
}

// Refused is an error for which there is no use in connecting again.
type Refused struct{ error }

func (r Refused) Unwrap() error { return r.error }

// Follower is a connection that keeps a copy up to date.
type Follower struct {
	c    net.Conn
	from io.Reader
}

// DialFollow connects to a server, in order to copy its database. The source is the folder of
// the database, or an address made with CREATE TOKEN TO COPY.
func DialFollow(source string) (*Follower, error) {
	var c net.Conn
	var err error
	h := hello{Follow: true}
	if IsAddress(source) {
		var login hello
		if c, login, err = dialNetwork(source); err != nil {
			return nil, err
		}
		h.Token = login.Token
	} else {
		if len(Path(source)) > maxPath {
			return nil, ErrNoServer
		}
		if c, err = net.Dial("unix", Path(source)); err != nil {
			return nil, ErrNoServer
		}
	}
	f, err := follow(c, h)
	if err != nil {
		c.Close()
	}
	return f, err
}

func follow(c net.Conn, h hello) (*Follower, error) {
	if err := json.NewEncoder(c).Encode(h); err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrFeedLost, err)
	}
	from := bufio.NewReader(c)
	line, err := from.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrFeedLost, err)
	}
	var r reply
	if err := json.Unmarshal(line, &r); err != nil {
		return nil, Refused{errors.New("the server gave an unexpected answer")}
	}
	if r.Error != "" {
		return nil, Refused{errors.New(r.Error)}
	}
	if !r.Follow {
		return nil, Refused{errors.New("the server is an earlier version, which cannot be followed; update it")}
	}
	return &Follower{c, from}, nil
}

// Into keeps a copy up to date until the connection ends. It calls note after saving
// each batch.
func (f *Follower) Into(c *aurex.Copy, note func(engine.Batch)) error {
	return c.Follow(f.from, f.c, note)
}

// Close ends the connection.
func (f *Follower) Close() error { return f.c.Close() }
