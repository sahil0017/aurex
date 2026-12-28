package local

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/core/engine"
)

const (
	loginTime   = 10 * time.Second // to connect and log in
	loginSize   = 4 << 10
	maxStranger = 64 // connections that have not logged in
	replyTime   = time.Minute
)

// ListenNetwork also serves clients at a TCP address, such as ":7878". They must log in
// with a token, and everything is encrypted. It returns the address and the fingerprint
// of the certificate that clients must check. Call it before Serve.
func (s *Server) ListenNetwork(address string) (net.Addr, string, error) {
	cert, fingerprint, err := s.db.Identity()
	if err != nil {
		return nil, "", err
	}
	l, err := net.Listen("tcp", address)
	if err != nil {
		return nil, "", err
	}
	// The handshake happens in login, under its time limit.
	s.network = tls.NewListener(l, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
	s.strangers = make(chan struct{}, maxStranger)
	return l.Addr(), fingerprint, nil
}

// remote serves a client from the network.
func (s *Server) remote(c net.Conn) {
	defer c.Close()
	select {
	case s.strangers <- struct{}{}:
	default:
		return // too many are logging in
	}
	in := bufio.NewReaderSize(c, loginSize)
	c.SetDeadline(time.Now().Add(loginTime))
	line, err := in.ReadSlice('\n') // fails if longer than the reader's space
	<-s.strangers
	if err != nil {
		return
	}
	h, err := parseHello(line)
	if err != nil {
		reply{Error: err.Error()}.to(c)
		return
	}
	s.admit(c, in, h)
}

// admit logs in whoever sent a hello over the network, and serves them.
func (s *Server) admit(c net.Conn, in *bufio.Reader, h hello) {
	if h.Follow {
		if err := s.db.MayCopy(h.Token); err != nil {
			reply{Error: err.Error()}.to(c)
			return
		}
		c.SetDeadline(time.Time{})
		host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
		s.feed(c, in, host, func() error { return s.db.MayCopy(h.Token) })
		return
	}
	if h.Host != nil {
		s.host(c, h)
		return
	}
	var ses *aurex.Session
	var err error
	hosted := h.Tenant != ""
	if hosted {
		ses, err = s.db.HostedSession(h.Token, h.Tenant, h.Agent, h.Locked, h.Servers)
	} else {
		ses, err = s.db.Login(h.Token)
	}
	if e := (*aurex.Elsewhere)(nil); errors.As(err, &e) {
		s.relay(c, in, h, e)
		return
	}
	if err == nil && !hosted && h.Agent != "" && h.Agent != ses.Agent() {
		ses, err = nil, agent.ErrLogin
	}
	if err != nil {
		reply{Error: err.Error()}.to(c)
		return
	}
	c.SetDeadline(time.Time{})
	s.session(patient{c}, in, ses)
}

// patient gives up on a client that does not read its replies, which could otherwise
// keep a transaction open forever.
type patient struct{ net.Conn }

func (c patient) Write(b []byte) (int, error) {
	c.SetWriteDeadline(time.Now().Add(replyTime))
	return c.Conn.Write(b)
}

// IsAddress reports whether s is the address of a server on a network, rather than a folder.
func IsAddress(s string) bool { return strings.HasPrefix(s, "aurex://") }

// An address says where a database is served and how to log in:
//
//	aurex://AGENT:TOKEN@host:7878?cert=FINGERPRINT
//
// For a cluster it has several hosts, with commas between them.
type addressParts struct {
	user, token string
	hosts       []string // host:port
	cert        string
}

func address(user, token string, hosts []string, cert string) string {
	return "aurex://" + url.UserPassword(user, token).String() + "@" + strings.Join(hosts, ",") + "?cert=" + cert
}

func parseAddress(address string) (a addressParts, err error) {
	bad := errors.New("an address looks like aurex://AGENT:TOKEN@host:7878?cert=FINGERPRINT") // it must not show the token
	// The hosts are taken out first, as a URL can have only one.
	before, rest, ok := strings.Cut(address, "@")
	i := strings.IndexAny(rest, "/?")
	if !ok || i < 0 || !IsAddress(address) {
		return a, bad
	}
	u, err := url.Parse(before + "@host" + rest[i:])
	if err != nil {
		return a, bad
	}
	a.token = u.User.Username()
	if token, ok := u.User.Password(); ok {
		a.user, a.token = a.token, token // the server checks that they belong together
	}
	a.cert = strings.ToLower(u.Query().Get("cert"))
	if b, err := hex.DecodeString(a.cert); err != nil || len(b) != sha256.Size || a.token == "" {
		return a, bad
	}
	for h := range strings.SplitSeq(rest[:i], ",") {
		one, err := url.Parse("aurex://" + h)
		if err != nil || one.Hostname() == "" || one.Host != h {
			return a, bad
		}
		port := one.Port()
		if port == "" {
			port = aurex.DefaultPort
		}
		a.hosts = append(a.hosts, net.JoinHostPort(one.Hostname(), port))
	}
	return a, nil
}

// dialHost connects to a server and checks that its certificate is the one expected.
func dialHost(host, cert string, limit time.Duration) (net.Conn, error) {
	return dialHostContext(context.Background(), host, cert, limit)
}

func dialHostContext(ctx context.Context, host, cert string, limit time.Duration) (net.Conn, error) {
	conf := &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The certificate is not signed by an authority. It must be exactly the one expected.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) > 0 {
				if sum := sha256.Sum256(raw[0]); hex.EncodeToString(sum[:]) == cert {
					return nil
				}
			}
			return errors.New("this is not the expected server: its certificate has another fingerprint")
		},
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	c, err := (&tls.Dialer{Config: conf}).DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", host, err)
	}
	return c, nil
}

const clusterDial = 2 * time.Second // for each server, when there are others to try

// DialNetwork starts a session on a server elsewhere, at an address such as CREATE TOKEN
// gives. The session is locked to the token's agent. An address without the agent, as earlier
// versions gave, works too. With several hosts it finds the one that leads, and if there is
// none for some time, one where the database can at least be read.
func DialNetwork(address string) (*Client, error) {
	a, err := parseAddress(address)
	if err != nil {
		return nil, err
	}
	return a.dial(context.Background(), hello{Agent: a.user, Token: a.token})
}

// dial says hello to a server, or to the one that leads.
func (a addressParts) dial(ctx context.Context, h hello) (*Client, error) {
	try := func(host string, limit time.Duration) (*Client, error) {
		c, err := dialHostContext(ctx, host, a.cert, limit)
		if err != nil {
			return nil, err
		}
		defer context.AfterFunc(ctx, func() { c.Close() })()
		c.SetDeadline(time.Now().Add(2 * loginTime)) // it may have to look for another server itself
		k, err := newClient(c, h)
		if err == nil {
			c.SetDeadline(time.Time{})
		}
		return k, err
	}
	if len(a.hosts) == 1 {
		return try(a.hosts[0], loginTime)
	}
	for begun := time.Now(); ; time.Sleep(300 * time.Millisecond) {
		if ctx.Err() != nil {
			return nil, engine.ErrStopped
		}
		var reader *Client
		var errs []error
		for _, host := range a.hosts {
			k, err := try(host, clusterDial)
			switch {
			case err != nil:
				errs = append(errs, err)
			case !k.last.Copy:
				if reader != nil {
					reader.Close()
				}
				return k, nil
			case reader == nil:
				reader = k
			default:
				k.Close()
			}
		}
		if time.Since(begun) < loginTime && !(reader == nil && refused(errs)) {
			if reader != nil {
				reader.Close()
			}
			continue
		}
		if reader != nil {
			return reader, nil
		}
		return nil, errors.Join(errs...)
	}
}

// refused reports whether servers answered, and all of them refused the login.
func refused(errs []error) bool {
	n := 0
	for _, err := range errs {
		if err.Error() == agent.ErrLogin.Error() {
			n++
		} else if err.Error() == errChanging.Error() {
			return false
		}
	}
	return n > 0
}

// dialNetwork connects to a single server.
func dialNetwork(address string) (_ net.Conn, h hello, _ error) {
	a, err := parseAddress(address)
	if err != nil {
		return nil, h, err
	}
	if len(a.hosts) > 1 {
		return nil, h, errors.New("give the address of one server")
	}
	c, err := dialHost(a.hosts[0], a.cert, loginTime)
	return c, hello{Agent: a.user, Token: a.token}, err
}
