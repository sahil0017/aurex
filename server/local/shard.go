package local

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"github.com/sahil0017/aurex"
)

// maxHops is how often a client may be passed on. A tenant is one step away, unless databases
// are the shards of each other.
const maxHops = 3

// UseShards lets a database keep tenants on others. Listen does this too.
func UseShards(db *aurex.DB) {
	db.Reach(func(ctx context.Context, address string, c aurex.HostCall) (string, error) {
		a, err := parseAddress(address)
		if err != nil {
			return "", err
		}
		k, err := a.dial(ctx, hello{Token: a.token, Host: &c})
		if err != nil {
			return "", err
		}
		defer k.Close()
		if k.last.Copy {
			return "", errors.New("it can only be read at present, as none of its servers leads")
		}
		if k.last.Host == nil {
			return "", errors.New("it is an earlier version of AUREX; update it")
		}
		return k.last.Host.ID, nil
	})
}

// hostReply answers an aurex.HostCall.
type hostReply struct{ ID string }

// host answers another database that keeps tenants here.
func (s *Server) host(c net.Conn, h hello) {
	r := reply{Copy: s.db.IsCopy()}
	if !r.Copy { // or it looks for the server that leads
		id, err := s.db.Hosted(h.Token, *h.Host)
		if r.Host = (&hostReply{id}); err != nil {
			r = reply{Error: err.Error()}
		}
	}
	r.to(c)
}

// through is what to say to a shard for a client that came here for a tenant.
func through(e *aurex.Elsewhere, h hello) (a addressParts, _ hello, err error) {
	if a, err = parseAddress(e.Address); err != nil {
		return a, h, err
	}
	if h.Hops++; h.Hops > maxHops {
		return a, h, errors.New("the shards send this from one to another; see where INSPECT TENANTS says that the tenant is")
	}
	if h.Token == "" || h.Tenant != "" { // it came as the owner, here or of a database with a tenant here
		h.Token, h.Tenant, h.Servers = a.token, e.Tenant, strings.Join(a.hosts, ",")
	}
	return a, h, nil
}

// DialShard starts a session within a tenant that is on another shard, as its owner.
func DialShard(e *aurex.Elsewhere, agent string, locked bool) (*Client, error) {
	a, h, err := through(e, hello{Agent: agent, Locked: locked})
	if err != nil {
		return nil, err
	}
	return a.dial(context.Background(), h)
}

// relay passes a client on to the shard that has its tenant, until either ends it.
func (s *Server) relay(c net.Conn, in io.Reader, h hello, e *aurex.Elsewhere) {
	a, h, err := through(e, h)
	var k *Client
	if err == nil {
		k, err = a.dial(s.open, h)
	}
	if err != nil {
		reply{Error: err.Error()}.to(c)
		return
	}
	defer k.Close()
	c.SetDeadline(time.Time{})
	to := patient{c}
	if !k.last.to(to) {
		return
	}
	// The reply ended with a newline, which the decoder has left.
	from := bufio.NewReader(io.MultiReader(k.r.Buffered(), k.c))
	if _, err := from.ReadByte(); err != nil {
		return
	}
	go func() {
		io.Copy(patient{k.c}, in)
		k.c.Close()
	}()
	io.Copy(to, from)
	c.Close() // which ends the other direction
}
