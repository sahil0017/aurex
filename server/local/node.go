package local

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	mrand "math/rand/v2"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

// A cluster is a few servers with a copy of one database each. One leads, and takes all
// changes. If it is lost, the others choose another. This is Raft, with the database in place
// of Raft's log:
//
//   - The engine's Position says how far a copy is, as the last entry of a log does.
//   - A change is saved once more than half of the servers have it (engine.RequireCopies).
//   - A server votes once in each term, and only for one that is at least as far as itself.
//     More than half must vote for the leader, and one of those has any change that was saved.
//   - A leader begins its term with a commit of its own, which comes before all others.
//   - A copy that has voted in a later term confirms nothing more to the leader of an earlier.
//   - Where Raft compares logs, the copy compares pages, and gives up what the leader lacks.
//
// A server whose folder is empty does not vote. It may have had changes that it confirmed, and
// have lost them with its disk. So the first server leads alone until enough others have
// the database: see ClusterConfig.Alone.

// ClusterConfig is what a server remembers besides the database. It is in the file
// engine.ClusterName, and is saved before anything is said that depends on it.
type ClusterConfig struct {
	Me     string   // this server's place in Hosts
	Hosts  []string // host:port of every server
	Secret string   // shared by the servers
	Cert   string   // the fingerprint of the certificate they all have

	Term uint64 // the latest that this server knows of
	Vote string // whom it voted for in that term, if anyone

	// Alone is set on the server that the cluster began with, until so many others have
	// the database that they and it are more than half. Until then nobody else can lead, so it
	// needs no votes. Given are those it has offered the database to.
	Alone bool     `json:",omitempty"`
	Given []string `json:",omitempty"`
}

func (c ClusterConfig) save(files vfs.FS, dir string) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, engine.ClusterName)
	f, err := files.Create(path + ".tmp")
	if err != nil {
		return err
	}
	_, err = f.WriteAt(append(b, '\n'), 0)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := files.Rename(path+".tmp", path); err != nil {
		return err
	}
	return files.SyncDir(dir)
}

func loadCluster(files vfs.FS, dir string) (c ClusterConfig, err error) {
	f, err := files.Open(filepath.Join(dir, engine.ClusterName))
	if err != nil {
		return c, err
	}
	defer f.Close()
	n, err := f.Size()
	if err != nil {
		return c, err
	}
	b := make([]byte, n)
	if _, err := f.ReadAt(b, 0); err != nil && !errors.Is(err, io.EOF) {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil || !slices.Contains(c.Hosts, c.Me) || c.Secret == "" {
		return c, fmt.Errorf("%w: the file %s in %s", engine.ErrCorrupt, engine.ClusterName, dir)
	}
	return c, nil
}

func checkHosts(hosts []string) error {
	for i, h := range hosts {
		if host, port, err := net.SplitHostPort(h); err != nil || host == "" || port == "" {
			return fmt.Errorf("%q is not of the form host:port", h)
		}
		if slices.Contains(hosts[:i], h) {
			return fmt.Errorf("%s is given twice", h)
		}
	}
	if len(hosts) < 3 {
		return errors.New("a cluster needs at least three servers, as more than half must be left if one is lost")
	}
	return nil
}

// StartCluster makes a database that nothing has open the first of a cluster, whose
// servers will be at the hosts given, this one first. It returns an address for each of the
// others to join with.
func StartCluster(dir string, o aurex.Options, hosts []string) (join []string, err error) {
	if err := checkHosts(hosts); err != nil {
		return nil, err
	}
	db, err := aurex.Open(dir, o)
	if err != nil {
		return nil, err
	}
	_, cert, err := db.Identity()
	if err = errors.Join(err, db.Close()); err != nil {
		return nil, err
	}
	c := ClusterConfig{Me: hosts[0], Hosts: hosts, Secret: rand.Text(), Cert: cert, Alone: true}
	if err := c.save(filesOf(o), dir); err != nil {
		return nil, err
	}
	for _, h := range hosts[1:] {
		mine := slices.DeleteFunc(slices.Clone(hosts), func(x string) bool { return x == h })
		join = append(join, address("cluster", c.Secret, append([]string{h}, mine...), cert))
	}
	return join, nil
}

// JoinCluster makes an empty folder ready for another server of a cluster, and returns which.
func JoinCluster(dir string, o aurex.Options, join string) (me string, err error) {
	a, err := parseAddress(join)
	if err != nil {
		return "", err
	}
	if a.user != "cluster" {
		return "", errors.New("this is not the address that starting the cluster gave")
	}
	if err := checkHosts(a.hosts); err != nil {
		return "", err
	}
	files := filesOf(o)
	if names, err := files.List(dir); err == nil && len(names) > 0 {
		return "", fmt.Errorf("%s is not empty", dir)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := files.MkdirAll(dir); err != nil {
		return "", err
	}
	me = a.hosts[0]
	return me, ClusterConfig{Me: me, Hosts: a.hosts, Secret: a.token, Cert: a.cert}.save(files, dir)
}

func filesOf(o aurex.Options) vfs.FS {
	if o.Engine.FS != nil {
		return o.Engine.FS
	}
	return vfs.OS{}
}

// Times are how patient the servers of a cluster are.
type Times struct {
	Beat    time.Duration // between signs of life from the leader
	Elect   time.Duration // without one, after which another may be chosen
	Resign  time.Duration // for a leader that does not hear from half of the others
	Confirm time.Duration // for others to save a change
}

// DefaultTimes suit servers near each other.
var DefaultTimes = Times{300 * time.Millisecond, 1500 * time.Millisecond, 5 * time.Second, 10 * time.Second}

// clusterCall is what one server of a cluster asks another, in its hello.
type clusterCall struct {
	Secret string
	From   string
	Ask    string // "leader", "would you vote", "vote" or "follow"
	Term   uint64
	At     engine.Position
}

type clusterReply struct {
	Term  uint64
	Leads bool `json:",omitempty"`
	Yes   bool `json:",omitempty"`
}

// Node is a server of a cluster.
type Node struct {
	Times Times
	// Dial connects to another server, and Serve receives what others connect. Those that are
	// not set use the network.
	Dial func(host string) (net.Conn, error)
	Log  func(string)

	dir   string
	o     aurex.Options
	files vfs.FS

	fixed ClusterConfig // as it was at the beginning; the servers and the secret stay the same

	mu       sync.Mutex
	conf     ClusterConfig
	at       engine.Position
	has      bool // the database, at that position
	leads    bool
	resigned chan struct{}        // closed when it must stop leading
	why      string               // that was
	heard    time.Time            // from the leader
	acks     map[string]time.Time // when each copy last showed that it is there
	feeding  map[string]bool
	srv      *Server // for clients at present, or nil
	db       *aurex.DB
	feeds    sync.WaitGroup // using db
	enough   chan struct{}  // told when a copy has confirmed something
	conns    map[net.Conn]bool
	stopped  bool
	wg       sync.WaitGroup
	stop     chan struct{}
	unknown  chan struct{} // holds a token for each connection that has not said what it is
	known    chan struct{} // closed once the certificate can be had
	cert     tls.Certificate
}

// IsNode reports whether a folder belongs to a cluster.
func IsNode(dir string) bool {
	names, err := vfs.OS{}.List(dir)
	return err == nil && slices.Contains(names, engine.ClusterName)
}

// NewNode prepares the server that a folder was made for by StartCluster or JoinCluster.
func NewNode(dir string, o aurex.Options) (*Node, error) {
	n := &Node{
		Times: DefaultTimes, Log: func(string) {}, dir: dir, o: o, files: filesOf(o),
		conns: map[net.Conn]bool{}, stop: make(chan struct{}), known: make(chan struct{}),
		unknown: make(chan struct{}, maxStranger), enough: make(chan struct{}, 1),
	}
	n.o.Engine.Cluster = true
	n.Dial = n.dialTLS
	var err error
	n.conf, err = loadCluster(n.files, dir)
	n.fixed = n.conf
	return n, err
}

// Me is this server's address among the servers of the cluster.
func (n *Node) Me() string { return n.fixed.Me }

func (n *Node) say(format string, a ...any) { n.Log(fmt.Sprintf(format, a...)) }

func (n *Node) others() []string {
	return slices.DeleteFunc(slices.Clone(n.fixed.Hosts), func(h string) bool { return h == n.fixed.Me })
}

// half is how many others make more than half of the servers together with this one.
func (n *Node) half() int { return len(n.fixed.Hosts) / 2 }

// Stop makes Run return.
func (n *Node) Stop() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.stopped {
		n.stopped = true
		close(n.stop)
	}
}

func (n *Node) stopping() bool {
	select {
	case <-n.stop:
		return true
	default:
		return false
	}
}

func (n *Node) sleep(d time.Duration) {
	select {
	case <-n.stop:
	case <-time.After(d):
	}
}

// Run follows and leads in turn, until Stop, or until something is wrong with this server.
func (n *Node) Run() error {
	var err error
	for err == nil && !n.stopping() {
		var won bool
		if won, err = n.follow(); err == nil && won && !n.stopping() {
			err = n.lead()
		}
	}
	n.Stop()
	n.mu.Lock()
	for c := range n.conns {
		c.Close()
	}
	n.mu.Unlock()
	n.wg.Wait()
	return err
}

// serve lets clients use the database, or read it if it is a copy.
func (n *Node) serve(db *aurex.DB) error {
	db.Hosts(n.fixed.Hosts)
	srv, err := Listen(db, n.dir)
	if err != nil {
		return err
	}
	go srv.Serve()
	cert, _, err := db.Identity()
	if err != nil {
		return errors.Join(err, srv.Close())
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.srv, n.db = srv, db
	if n.cert.Certificate == nil {
		n.cert = cert
		close(n.known)
	}
	return nil
}

func (n *Node) unserve() error {
	n.mu.Lock()
	srv := n.srv
	n.srv, n.db = nil, nil
	n.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Close()
}

// follow keeps the copy up to date from whoever leads. It returns when this server has been
// chosen to lead.
func (n *Node) follow() (won bool, err error) {
	c, err := aurex.OpenCopy(n.dir, n.o)
	if err != nil {
		return false, err
	}
	defer func() {
		n.mu.Lock()
		n.has = false // until the folder is open again, nobody can say how far it is
		n.mu.Unlock()
		err = errors.Join(err, n.unserve(), c.Close())
	}()
	at, err := c.Position()
	if err != nil {
		return false, err
	}
	show := func() error {
		n.mu.Lock()
		done := n.srv != nil
		n.mu.Unlock()
		if done || c.DB() == nil {
			return nil
		}
		return n.serve(c.DB())
	}
	if err := show(); err != nil {
		return false, err
	}
	n.mu.Lock()
	n.at, n.has, n.heard = at, c.DB() != nil, time.Now()
	alone := n.conf.Alone
	n.mu.Unlock()
	if alone {
		return n.leadAlone()
	}
	patience := n.patience()
	for !n.stopping() {
		if host, term := n.findLeader(); host != "" {
			if err := n.followTo(c, host, term, show); err != nil {
				return false, err
			}
			patience = n.patience()
		}
		n.mu.Lock()
		late := n.has && time.Since(n.heard) > patience
		n.mu.Unlock()
		if late {
			if won, err := n.campaign(); won || err != nil {
				return won, err
			}
			patience = n.patience()
			n.mu.Lock()
			n.heard = time.Now() // so that others may try first
			n.mu.Unlock()
		}
		n.sleep(n.Times.Beat / 2)
	}
	return false, nil
}

// patience differs each time, so that servers seldom ask for votes at the same time.
func (n *Node) patience() time.Duration {
	return n.Times.Elect + mrand.N(n.Times.Elect)
}

// followTo receives changes from a leader until the connection ends. An error is for what
// is wrong with this server itself.
func (n *Node) followTo(c *aurex.Copy, host string, term uint64, show func() error) error {
	n.mu.Lock()
	known := n.conf.Term
	n.mu.Unlock()
	if known > term {
		return nil // an earlier leader, which will find out
	}
	conn, from, r, err := n.ask(host, clusterCall{Ask: "follow", Term: known}, n.Times.Elect)
	if err != nil {
		return nil
	}
	defer conn.Close()
	defer n.closeOnStop(conn)()
	if !r.Yes {
		return n.learn(r.Term)
	}
	if err := n.accept(host, r.Term); err != nil {
		return err
	}
	term = r.Term
	c.Confirming(func(at engine.Position) error { return n.mayConfirm(term, at) })
	joined := false
	var failed error
	// The leader sends something all the time. If it does not, it is gone.
	err = c.Follow(hearing{n, conn, from}, conn, func(engine.Batch) {
		if !joined {
			n.say("following %s", host)
		}
		joined = true
		if failed == nil {
			if failed = show(); failed != nil {
				conn.Close()
			}
		}
	})
	if failed != nil {
		return failed
	}
	if joined && !n.stopping() {
		n.say("lost %s", host)
	}
	if errors.Is(err, engine.ErrFeedLost) {
		return nil
	}
	return err
}

// accept notes who leads in a term, as if this server had voted for it. It may have, and have
// lost that with its disk, and it must not vote for another.
func (n *Node) accept(host string, term uint64) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if term < n.conf.Term || term == n.conf.Term && n.conf.Vote != "" {
		return nil
	}
	c := n.conf
	c.Term, c.Vote = term, host
	return n.remember(c)
}

// mayConfirm is asked when the copy is at a position, before the leader of a term is told.
// Whoever was voted for since then does not have the change.
func (n *Node) mayConfirm(term uint64, at engine.Position) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.at, n.has = at, true
	if n.conf.Term != term {
		return fmt.Errorf("%w: there is a later term", engine.ErrFeedLost)
	}
	n.heard = time.Now()
	return nil
}

// hearing notes that the leader is there while it sends.
type hearing struct {
	n    *Node
	c    net.Conn
	from io.Reader
}

func (h hearing) Read(b []byte) (int, error) {
	h.c.SetReadDeadline(time.Now().Add(h.n.Times.Elect))
	k, err := h.from.Read(b)
	if k > 0 {
		h.n.mu.Lock()
		h.n.heard = time.Now()
		h.n.mu.Unlock()
	}
	return k, err
}

func (n *Node) closeOnStop(c net.Conn) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-n.stop:
			c.Close()
		case <-done:
		}
	}()
	return func() { close(done) }
}

// learn notes a later term, in which this server has not voted.
func (n *Node) learn(term uint64) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.learnLocked(term)
}

func (n *Node) learnLocked(term uint64) error {
	if term <= n.conf.Term {
		return nil
	}
	c := n.conf
	c.Term, c.Vote = term, ""
	return n.remember(c)
}

// remember saves the configuration before it is acted on. The lock must be held.
func (n *Node) remember(c ClusterConfig) error {
	if err := c.save(n.files, n.dir); err != nil {
		n.resign("cannot save the state of the cluster: " + err.Error())
		return err
	}
	n.conf = c
	return nil
}

// askAll asks the others at the same time, and returns the answers that came in time.
func (n *Node) askAll(q clusterCall) map[string]clusterReply {
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := map[string]clusterReply{}
	for _, h := range n.others() {
		wg.Go(func() {
			c, _, r, err := n.ask(h, q, n.Times.Elect/2)
			if err != nil {
				return
			}
			c.Close()
			mu.Lock()
			out[h] = r
			mu.Unlock()
		})
	}
	wg.Wait()
	return out
}

func (n *Node) findLeader() (host string, term uint64) {
	for h, r := range n.askAll(clusterCall{Ask: "leader"}) {
		if r.Leads && (host == "" || r.Term > term) {
			host, term = h, r.Term
		}
	}
	return host, term
}

// campaign asks for votes. It first asks whether it would get them, so that a server which
// cannot win, or cannot reach the others, does not disturb a leader with a later term.
func (n *Node) campaign() (won bool, err error) {
	n.mu.Lock()
	term, at := n.conf.Term+1, n.at
	n.mu.Unlock()
	count := func(ask string) (int, error) {
		yes := 0
		for _, r := range n.askAll(clusterCall{Ask: ask, Term: term, At: at}) {
			if r.Yes {
				yes++
			}
			if r.Term > term {
				if err := n.learn(r.Term); err != nil {
					return 0, err
				}
			}
		}
		return yes, nil
	}
	if yes, err := count("would you vote"); err != nil || yes < n.half() {
		return false, err
	}
	n.mu.Lock()
	if n.conf.Term+1 != term { // it voted for another meanwhile
		n.mu.Unlock()
		return false, nil
	}
	c := n.conf
	c.Term, c.Vote = term, c.Me
	err = n.remember(c)
	n.mu.Unlock()
	if err != nil {
		return false, err
	}
	yes, err := count("vote")
	if err != nil || yes < n.half() {
		return false, err
	}
	return n.become(term), nil
}

// become makes this the leader, unless there is a later term by now.
func (n *Node) become(term uint64) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.conf.Term != term || n.conf.Vote != n.conf.Me {
		return false
	}
	n.leads, n.resigned, n.acks, n.feeding = true, make(chan struct{}), map[string]time.Time{}, map[string]bool{}
	return true
}

func (n *Node) leadAlone() (bool, error) {
	n.mu.Lock()
	c := n.conf
	c.Term++
	c.Vote = c.Me
	err := n.remember(c)
	n.mu.Unlock()
	return err == nil && n.become(c.Term), err
}

// resign ends this server's lead. The lock must be held.
func (n *Node) resign(why string) {
	if !n.leads {
		return
	}
	n.leads, n.why = false, why
	close(n.resigned)
	if n.db != nil {
		n.db.Resign()
	}
}

// lead serves the database until another has to lead.
func (n *Node) lead() error {
	n.mu.Lock()
	term, resigned, began := n.conf.Term, n.resigned, time.Now()
	n.mu.Unlock()
	o := n.o
	o.Engine.Term = term
	db, err := aurex.Open(n.dir, o)
	if err != nil {
		return err
	}
	// All it committed so far is confirmed together with the first change that is.
	db.RequireCopies(n.half(), n.Times.Confirm)
	n.mu.Lock()
	n.db = db     // others can follow
	if !n.leads { // it ended while the database was being opened
		db.Resign()
	}
	alone := n.conf.Alone
	n.mu.Unlock()
	n.say("leading, term %d", term)
	served := false
	for done := false; !done; {
		// Clients wait until changes can be saved, and until more than half have what they would
		// read. The first server is there from the beginning, so that others can be made.
		if !served && (alone || db.Copies() >= n.half()) {
			served = true
			if err = n.serve(db); err != nil {
				n.mu.Lock()
				n.resign(err.Error())
				n.mu.Unlock()
				break
			}
		}
		select {
		case <-n.enough:
		case <-resigned:
			done = true
		case <-n.stop:
			n.mu.Lock()
			n.resign("stopped")
			n.mu.Unlock()
			done = true
		case <-time.After(n.Times.Beat):
			err := db.Failed()
			n.mu.Lock()
			if err != nil {
				n.resign(err.Error())
			}
			near := 0
			for _, at := range n.acks {
				if time.Since(at) < n.Times.Resign {
					near++
				}
			}
			if near < n.half() && !n.conf.Alone && time.Since(began) > n.Times.Resign {
				n.resign("too few of the others can be reached")
			}
			n.mu.Unlock()
		}
	}
	n.mu.Lock()
	why := n.why
	n.mu.Unlock()
	n.say("no longer leading: %s", why)
	err = errors.Join(err, n.unserve()) // after which no feed begins
	n.feeds.Wait()
	return errors.Join(err, db.Close())
}

// Handle serves a connection from a client or another server, until it ends.
func (n *Node) Handle(c net.Conn) {
	defer c.Close()
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		return
	}
	n.conns[c] = true
	n.wg.Add(1)
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		delete(n.conns, c)
		n.mu.Unlock()
		n.wg.Done()
	}()
	select {
	case n.unknown <- struct{}{}:
	default:
		return // too many
	}
	c.SetDeadline(time.Now().Add(loginTime))
	in := bufio.NewReaderSize(c, loginSize)
	line, err := in.ReadSlice('\n')
	<-n.unknown
	if err != nil {
		return
	}
	h, err := parseHello(line)
	if err != nil {
		reply{Error: err.Error()}.to(c)
		return
	}
	if h.Cluster == nil {
		n.mu.Lock()
		srv := n.srv
		n.mu.Unlock()
		if srv == nil || !srv.enter(c, func() { srv.admit(c, in, h) }) {
			reply{Error: errChanging.Error()}.to(c)
		}
		return
	}
	q := *h.Cluster
	if subtle.ConstantTimeCompare([]byte(q.Secret), []byte(n.fixed.Secret)) != 1 || !slices.Contains(n.others(), q.From) {
		reply{Error: "this is not a server of the cluster"}.to(c)
		return
	}
	if q.Ask == "follow" {
		n.feed(c, in, q)
		return
	}
	r := n.answer(q)
	reply{Cluster: &r}.to(c)
}

var errChanging = errors.New("this server is not ready; try again in a moment, or another one")

func (n *Node) answer(q clusterCall) clusterReply {
	n.mu.Lock()
	defer n.mu.Unlock()
	no := func() clusterReply { return clusterReply{Term: n.conf.Term, Leads: n.leads && n.db != nil} }
	if q.Ask == "leader" {
		return no()
	}
	pre := q.Ask == "would you vote"
	if n.leads {
		// The others would vote, so they do not hear from this one.
		if q.Ask == "vote" && q.Term > n.conf.Term {
			n.resign("another is being chosen")
		}
		return no()
	}
	if !n.has || n.conf.Alone || q.At.Less(n.at) || q.Term < n.conf.Term || time.Since(n.heard) < n.Times.Elect && n.conf.Vote != q.From {
		if !pre && n.has && time.Since(n.heard) >= n.Times.Elect {
			n.learnLocked(q.Term) // or this one, which is further, would ask for votes in a term that has passed
		}
		return no()
	}
	if pre {
		return clusterReply{Term: n.conf.Term, Yes: q.Term > n.conf.Term}
	}
	c := n.conf
	if q.Term > c.Term {
		c.Term, c.Vote = q.Term, ""
	}
	if c.Vote != "" && c.Vote != q.From {
		return no()
	}
	c.Vote = q.From
	if n.remember(c) != nil {
		return no()
	}
	n.heard = time.Now() // give it time to begin
	return clusterReply{Term: c.Term, Yes: true}
}

// feed keeps another server's copy up to date.
func (n *Node) feed(c net.Conn, in *bufio.Reader, q clusterCall) {
	n.mu.Lock()
	if n.leads && q.Term > n.conf.Term {
		n.resign("there is a later term")
	}
	term, db, resigned, ok := n.conf.Term, n.db, n.resigned, n.leads && n.db != nil && !n.feeding[q.From]
	if ok && n.conf.Alone && !slices.Contains(n.conf.Given, q.From) {
		// So few that they could not choose a leader without this server.
		if ok = len(n.conf.Given) < n.half(); ok {
			conf := n.conf
			conf.Given = append(slices.Clone(conf.Given), q.From)
			ok = n.remember(conf) == nil
		}
	}
	if ok {
		n.feeding[q.From] = true
		n.feeds.Add(1)
		defer n.feeds.Done()
	}
	n.mu.Unlock()
	if !(reply{Cluster: &clusterReply{Term: term, Yes: ok}}).to(c) || !ok {
		if ok {
			n.fed(q.From, resigned)
		}
		return
	}
	defer n.fed(q.From, resigned)
	ended := make(chan struct{})
	defer close(ended)
	go func() {
		select {
		case <-resigned:
			c.Close()
		case <-ended:
		}
	}()
	c.SetDeadline(time.Time{})
	near := func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.resigned == resigned {
			n.acks[q.From] = time.Now()
		}
	}
	near()
	db.FeedEvery(n.Times.Beat, told{in, near}, patient{c}, q.From, func(confirmed uint64) error {
		select {
		case <-resigned:
			return errors.New("no longer leading")
		default:
		}
		if confirmed > 0 {
			return n.confirmed()
		}
		return nil
	})
}

func (n *Node) fed(host string, resigned chan struct{}) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.resigned == resigned {
		delete(n.feeding, host)
	}
}

// confirmed notes that a copy has everything. Once enough do, this server needs votes.
func (n *Node) confirmed() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	select {
	case n.enough <- struct{}{}:
	default:
	}
	if !n.conf.Alone || n.db == nil || n.db.Copies() < n.half() {
		return nil
	}
	c := n.conf
	c.Alone, c.Given = false, nil
	return n.remember(c)
}

// told calls near whenever something is read.
type told struct {
	io.Reader
	near func()
}

func (t told) Read(b []byte) (int, error) {
	n, err := t.Reader.Read(b)
	if n > 0 {
		t.near()
	}
	return n, err
}

// ask sends a call to another server and returns its answer, and the connection.
func (n *Node) ask(host string, q clusterCall, limit time.Duration) (net.Conn, *bufio.Reader, clusterReply, error) {
	fail := func(c net.Conn, err error) (net.Conn, *bufio.Reader, clusterReply, error) {
		if c != nil {
			c.Close()
		}
		return nil, nil, clusterReply{}, err
	}
	c, err := n.Dial(host)
	if err != nil {
		return fail(nil, err)
	}
	c.SetDeadline(time.Now().Add(limit))
	q.Secret, q.From = n.fixed.Secret, n.fixed.Me
	if err := json.NewEncoder(c).Encode(hello{Cluster: &q}); err != nil {
		return fail(c, err)
	}
	from := bufio.NewReader(c)
	line, err := from.ReadBytes('\n')
	if err != nil {
		return fail(c, err)
	}
	var r reply
	if err := json.Unmarshal(line, &r); err != nil || r.Cluster == nil {
		return fail(c, fmt.Errorf("%s: %s", host, r.Error))
	}
	c.SetDeadline(time.Time{})
	return c, from, *r.Cluster, nil
}

func (n *Node) dialTLS(host string) (net.Conn, error) {
	return dialHost(host, n.fixed.Cert, n.Times.Elect/2)
}

// ListenNetwork serves clients and the other servers at an address until Stop. It returns once
// it listens, which is when this server has got the database for the first time, or at Stop.
func (n *Node) ListenNetwork(address string) error {
	l, err := net.Listen("tcp", address) // now, to find out early if the address is taken
	if err != nil {
		return err
	}
	go func() {
		<-n.stop
		l.Close()
	}()
	go func() {
		select {
		case <-n.known:
		case <-n.stop:
			return
		}
		n.mu.Lock()
		cert := n.cert
		n.mu.Unlock()
		in := tls.NewListener(l, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
		for {
			c, err := in.Accept()
			if err != nil {
				if n.stopping() {
					return
				}
				time.Sleep(10 * time.Millisecond) // too many files are open, perhaps
				continue
			}
			go n.Handle(c)
		}
	}()
	return nil
}
