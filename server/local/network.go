package local

import (
	"bufio"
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
	ses, err := s.login(c, in)
	<-s.strangers
	if ses == nil {
		if err != nil {
			reply{Error: err.Error()}.to(c)
		}
		return
	}
	s.session(patient{c}, in, ses)
}

func (s *Server) login(c net.Conn, in *bufio.Reader) (*aurex.Session, error) {
	c.SetDeadline(time.Now().Add(loginTime))
	line, err := in.ReadSlice('\n') // fails if longer than the reader's space
	if err != nil {
		return nil, nil
	}
	h, err := parseHello(line)
	if err != nil {
		return nil, err
	}
	ses, err := s.db.Login(h.Token)
	if err == nil && h.Agent != "" && h.Agent != ses.Agent() {
		ses, err = nil, agent.ErrLogin
	}
	if err != nil {
		return nil, err
	}
	return ses, c.SetDeadline(time.Time{})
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

// DialNetwork starts a session on a server elsewhere, at an address such as
// aurex://AGENT:TOKEN@host:7878?cert=FINGERPRINT, which CREATE TOKEN gives. The session is
// locked to the token's agent. An address without the agent, as earlier versions gave, works too.
func DialNetwork(address string) (*Client, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, errors.New("malformed address") // the error would show the token
	}
	h := hello{Token: u.User.Username()}
	if token, ok := u.User.Password(); ok {
		h = hello{Agent: h.Token, Token: token} // the server checks that they belong together
	}
	want, err := hex.DecodeString(u.Query().Get("cert"))
	if u.Scheme != "aurex" || h.Token == "" || u.Hostname() == "" || err != nil || len(want) != sha256.Size {
		return nil, errors.New("an address looks like aurex://AGENT:TOKEN@host:7878?cert=FINGERPRINT")
	}
	port := u.Port()
	if port == "" {
		port = aurex.DefaultPort
	}
	conf := &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The certificate is not signed by an authority. It must be exactly the one expected.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 || sha256.Sum256(raw[0]) != [sha256.Size]byte(want) {
				return errors.New("this is not the expected server: its certificate has another fingerprint")
			}
			return nil
		},
	}
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: loginTime}, "tcp", net.JoinHostPort(u.Hostname(), port), conf)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", u.Host, err)
	}
	return newClient(c, h)
}
