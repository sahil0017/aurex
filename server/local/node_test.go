package local

import (
	"errors"
	"fmt"
	"math/rand"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

// world is a few servers and the network between them, which can lose what is sent.
type world struct {
	t      *testing.T
	mu     sync.Mutex
	hosts  []string
	at     map[string]*running
	cut    map[[2]string]bool // both ways
	links  map[*link2]bool
	leader map[string]string // by term
	log    []string
	token  string
}

type running struct {
	n    *Node
	fs   *vfs.MemFS
	dir  string
	done chan error
}

// link2 is one end of a connection. Once it is lost, nothing more arrives, and nobody is told.
type link2 struct {
	net.Conn
	from, to string
	lost     *atomic.Bool
	gone     func()
}

func (l *link2) Write(b []byte) (int, error) {
	if l.lost.Load() {
		return len(b), nil
	}
	return l.Conn.Write(b)
}

func (l *link2) Read(b []byte) (int, error) {
	n, err := l.Conn.Read(b)
	if l.lost.Load() && err == nil { // what was on its way
		return l.Read(b)
	}
	return n, err
}

func (l *link2) Close() error { l.gone(); return l.Conn.Close() }

func (l *link2) CloseWrite() error { return l.Close() }

func pair(a, b string) [2]string { return [2]string{min(a, b), max(a, b)} }

func (w *world) dial(from, to string) (net.Conn, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.at[to]
	if r == nil || from != "" && w.at[from] == nil || w.cut[pair(from, to)] {
		return nil, errors.New("no route")
	}
	a, b := net.Pipe()
	lost := new(atomic.Bool)
	ends := [2]*link2{{Conn: a, from: from, to: to, lost: lost}, {Conn: b, from: from, to: to, lost: lost}}
	for _, l := range ends {
		l.gone = func() { w.mu.Lock(); delete(w.links, l); w.mu.Unlock() }
		w.links[l] = true
	}
	go r.n.Handle(ends[1])
	return ends[0], nil
}

// lose drops the connections that match.
func (w *world) lose(which func(from, to string) bool) {
	for l := range w.links {
		if which(l.from, l.to) {
			l.lost.Store(true)
		}
	}
}

var quick = Times{20 * time.Millisecond, 200 * time.Millisecond, 800 * time.Millisecond, 700 * time.Millisecond}

func (w *world) start(host, dir string, fs *vfs.MemFS) {
	w.t.Helper()
	n, err := NewNode(dir, aurex.Options{Engine: engine.Options{FS: fs, CheckpointBytes: 300 << 10}})
	if err != nil {
		w.t.Fatal(err)
	}
	n.Times = quick
	n.Dial = func(to string) (net.Conn, error) { return w.dial(host, to) }
	n.Log = func(s string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.log = append(w.log, fmt.Sprint(time.Now().Format("05.000 "), host, " ", s))
		if term, ok := strings.CutPrefix(s, "leading, term "); ok {
			if other := w.leader[term]; other != "" {
				w.t.Errorf("%s and %s both lead in term %s", other, host, term)
			}
			w.leader[term] = host
		}
	}
	r := &running{n, fs, dir, make(chan error, 1)}
	go func() { r.done <- n.Run() }()
	w.mu.Lock()
	w.at[host] = r
	w.mu.Unlock()
}

// kill cuts the power of a server, and returns its disk.
func (w *world) kill(host string, rng *rand.Rand) (dir string, fs *vfs.MemFS) {
	w.mu.Lock()
	r := w.at[host]
	w.at[host] = nil
	w.lose(func(from, to string) bool { return from == host || to == host })
	w.mu.Unlock()
	fs = r.fs.AfterCrash(rng) // what it still does is only to the old one
	r.n.Stop()
	<-r.done
	return r.dir, fs
}

func newWorld(t *testing.T, size int) *world {
	w := &world{t: t, at: map[string]*running{}, cut: map[[2]string]bool{}, links: map[*link2]bool{}, leader: map[string]string{}}
	dirs := make([]string, size)
	for i := range size {
		w.hosts = append(w.hosts, fmt.Sprintf("s%d:1", i))
		dir, err := os.MkdirTemp("", "ax")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		dirs[i] = dir
	}
	fs := vfs.NewMem()
	o := aurex.Options{Engine: engine.Options{FS: fs}}
	db, err := aurex.Open(dirs[0], o)
	if err != nil {
		t.Fatal(err)
	}
	s, err := db.Session("user", false)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := s.Exec(`CREATE TOKEN FOR user; CREATE COLLECTION t WITH SCHEMA {id: INT PRIMARY KEY}`)
	if err != nil {
		t.Fatal(err)
	}
	w.token = rs[0].Rows[0][0].(string)
	s.Close()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	join, err := StartCluster(dirs[0], o, w.hosts)
	if err != nil {
		t.Fatal(err)
	}
	w.start(w.hosts[0], dirs[0], fs)
	for i := 1; i < size; i++ {
		fs := vfs.NewMem()
		if me, err := JoinCluster(dirs[i], aurex.Options{Engine: engine.Options{FS: fs}}, join[i-1]); err != nil || me != w.hosts[i] {
			t.Fatal(err)
		}
		w.start(w.hosts[i], dirs[i], fs)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Log("\n" + strings.Join(w.log, "\n"))
		}
	})
	return w
}

// client connects to whoever leads, or returns nil.
func (w *world) client(rng *rand.Rand) *Client {
	for _, i := range rng.Perm(len(w.hosts)) {
		c, err := w.dial("", w.hosts[i])
		if err != nil {
			continue
		}
		c.SetDeadline(time.Now().Add(3 * time.Second))
		k, err := newClient(c, hello{Agent: "user", Token: w.token})
		if err != nil {
			continue
		}
		if !k.last.Copy {
			return k
		}
		k.Close()
	}
	return nil
}

func (w *world) stopAll() {
	for _, h := range w.hosts {
		if r := w.at[h]; r != nil {
			r.n.Stop()
		}
	}
	for _, h := range w.hosts {
		if r := w.at[h]; r != nil {
			if err := <-r.done; err != nil {
				w.t.Errorf("%s: %v", h, err)
			}
		}
	}
}

func TestClusterLosesNothing(t *testing.T) {
	for _, size := range []int{3, 5} {
		for seed := range int64(2) {
			t.Run(fmt.Sprintf("%d servers, seed %d", size, seed), func(t *testing.T) {
				t.Parallel()
				loseThings(t, size, seed)
			})
		}
	}
}

func loseThings(t *testing.T, size int, seed int64) {
	w := newWorld(t, size)
	rng := rand.New(rand.NewSource(seed))
	var mu sync.Mutex
	saved, unsaved := map[int]bool{}, map[int]bool{}
	var next atomic.Int64
	stop := make(chan struct{})
	var writers sync.WaitGroup
	for i := range 4 {
		writers.Go(func() {
			rng := rand.New(rand.NewSource(seed*100 + int64(i)))
			for {
				k := w.client(rng)
				for k != nil {
					id := int(next.Add(1))
					k.c.SetDeadline(time.Now().Add(3 * time.Second))
					_, err := k.Exec(`INSERT INTO t {id: $1}`, id)
					mu.Lock()
					if err == nil {
						saved[id] = true
					} else if strings.Contains(err.Error(), "nothing was saved") || strings.Contains(err.Error(), "only be read") {
						unsaved[id] = true
					}
					mu.Unlock()
					if err != nil {
						k.Close()
						k = nil
					}
					select {
					case <-stop:
						if k != nil {
							k.Close()
						}
						return
					default:
					}
				}
				select {
				case <-stop:
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
		})
	}
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(saved) }
	more := func(what string) { // it must work again
		t.Helper()
		was := count()
		for late := time.Now().Add(30 * time.Second); count() < was+20; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(late) {
				t.Fatalf("%s: nothing is saved any more (%d so far)", what, was)
			}
		}
	}
	for late := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) { // one without the database cannot vote
		have := 0
		for _, h := range w.hosts {
			n := w.at[h].n
			n.mu.Lock()
			if n.has || n.leads && n.db != nil {
				have++
			}
			n.mu.Unlock()
		}
		if have == size {
			break
		}
		if time.Now().After(late) {
			t.Fatal("not all get the database")
		}
	}
	more("at the start")
	leader := func() string {
		w.mu.Lock()
		defer w.mu.Unlock()
		for h, r := range w.at {
			if r != nil {
				r.n.mu.Lock()
				leads := r.n.leads
				r.n.mu.Unlock()
				if leads {
					return h
				}
			}
		}
		return w.hosts[0]
	}
	half := size / 2
	for round := range 9 {
		victims := rng.Perm(size)[:1+rng.Intn(half)]
		hosts := []string{leader()} // most of the time it is the leader that suffers
		if rng.Intn(4) == 0 {
			hosts = nil
		}
		for _, v := range victims {
			if h := w.hosts[v]; len(hosts) < half && (len(hosts) == 0 || hosts[0] != h) {
				hosts = append(hosts, h)
			}
		}
		if rng.Intn(2) == 0 {
			for _, h := range hosts {
				dir, fs := w.kill(h, rng)
				if rng.Intn(3) > 0 {
					time.Sleep(time.Duration(rng.Intn(300)) * time.Millisecond)
				}
				if rng.Intn(2) == 0 {
					more(fmt.Sprint("round ", round, " without ", h))
				}
				w.start(h, dir, fs)
			}
		} else { // cut off, while still running, and reachable by clients
			w.mu.Lock()
			alone := map[string]bool{}
			for _, h := range hosts {
				alone[h] = true
			}
			for _, a := range w.hosts {
				for _, b := range w.hosts {
					if alone[a] != alone[b] {
						w.cut[pair(a, b)] = true
					}
				}
			}
			w.lose(func(from, to string) bool { return w.cut[pair(from, to)] })
			w.mu.Unlock()
			more(fmt.Sprint("round ", round, ", cut off ", hosts))
			time.Sleep(time.Duration(rng.Intn(1200)) * time.Millisecond)
			w.mu.Lock()
			clear(w.cut)
			w.mu.Unlock()
		}
		more(fmt.Sprint("after round ", round))
	}
	close(stop)
	writers.Wait()
	// Once nothing is changed any more, all become the same.
	want := engine.Position{}
	for late := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		same := true
		want = engine.Position{}
		for _, h := range w.hosts {
			n := w.at[h].n
			n.mu.Lock()
			at, has := n.at, n.has
			if n.leads && n.db != nil {
				at, _ = n.db.Position()
				has = true
			}
			n.mu.Unlock()
			if want == (engine.Position{}) {
				want = at
			}
			same = same && has && at == want
		}
		if same {
			break
		}
		if time.Now().After(late) {
			t.Fatal("they do not become the same")
		}
	}
	w.stopAll()
	first := ""
	for _, h := range w.hosts {
		r := w.at[h]
		o := aurex.Options{Engine: engine.Options{FS: r.fs}}
		if err := aurex.Promote(r.dir, o); err != nil {
			t.Fatal(h, err)
		}
		db, err := aurex.Open(r.dir, o)
		if err != nil {
			t.Fatal(h, err)
		}
		s, err := db.Session("user", false)
		if err != nil {
			t.Fatal(err)
		}
		rs, err := s.Exec(`INSPECT DATABASE; FIND RECORDS IN t ORDER BY id LIMIT 1000000`)
		if err != nil {
			t.Fatal(h, err)
		}
		has := map[int]bool{}
		for _, row := range rs[1].Rows {
			var id int
			fmt.Sscan(fmt.Sprint(row[0]), &id)
			has[id] = true
		}
		lost, risen := 0, 0
		for id := range saved {
			if !has[id] {
				lost++
			}
		}
		for id := range unsaved {
			if has[id] {
				risen++
			}
		}
		if lost > 0 || risen > 0 {
			t.Errorf("%s: %d of %d saved changes are lost, and %d of %d that were not saved are there", h, lost, len(saved), risen, len(unsaved))
		}
		if all := fmt.Sprint(rs[1].Rows); first == "" {
			first = all
		} else if all != first {
			t.Errorf("%s differs", h)
		}
		s.Close()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d saved, %d refused, %d leaders", len(saved), len(unsaved), len(w.leader))
}

// A server that lost its disk must not help to choose a leader that lacks what was saved.
func TestEmptyServersDoNotVote(t *testing.T) {
	n := &Node{conf: ClusterConfig{Me: "a:1", Hosts: []string{"a:1", "b:1", "c:1"}, Term: 3}, Times: quick, dir: "/d", files: vfs.NewMem()}
	ask := func(what string, term uint64, at engine.Position) bool {
		return n.answer(clusterCall{From: "b:1", Ask: what, Term: term, At: at}).Yes
	}
	if ask("would you vote", 4, engine.Position{}) || ask("vote", 4, engine.Position{Term: 9}) {
		t.Fatal("voted without a database")
	}
	n.has, n.at, n.heard = true, engine.Position{Term: 2, Index: 7}, time.Now()
	n.conf.Term = 3
	if ask("vote", 4, n.at) || n.conf.Term != 3 {
		t.Fatal("voted while there is a leader")
	}
	n.heard = time.Time{}
	if ask("vote", 4, engine.Position{Term: 2, Index: 6}) || ask("vote", 4, engine.Position{Term: 1, Index: 9}) {
		t.Fatal("voted for one that is behind")
	}
	if n.heard = (time.Time{}); !ask("vote", 5, n.at) {
		t.Fatal("did not vote")
	}
	n.heard = time.Time{}
	if n.answer(clusterCall{From: "c:1", Ask: "vote", Term: 5, At: engine.Position{Term: 4}}).Yes {
		t.Fatal("voted twice in a term")
	}
	// What came from the leader of an earlier term is not confirmed, as b was chosen without it.
	if err := n.mayConfirm(4, engine.Position{Term: 4, Index: 1}); !errors.Is(err, engine.ErrFeedLost) {
		t.Fatal("confirmed to an earlier leader:", err)
	}
	if err := n.mayConfirm(5, engine.Position{Term: 5, Index: 1}); err != nil {
		t.Fatal(err)
	}
	// One that follows has as good as voted, even if it lost its disk since.
	if err := n.accept("b:1", 6); err != nil {
		t.Fatal(err)
	}
	n.heard = time.Time{}
	if n.answer(clusterCall{From: "c:1", Ask: "vote", Term: 6, At: engine.Position{Term: 9}}).Yes {
		t.Fatal("voted for a second leader in a term")
	}
	c, err := loadCluster(n.files, "/d")
	if err == nil || c.Vote != "b:1" || c.Term != 6 { // it has no secret here, which is the error
		t.Fatal("the vote was not saved:", c, err)
	}
}

func TestAddresses(t *testing.T) {
	cert := strings.Repeat("ab", 32)
	for in, want := range map[string]string{
		"aurex://a:tok@h:1?cert=":             "a tok [h:1]",
		"aurex://tok@h?cert=":                 " tok [h:7878]",
		"aurex://a%40b:t@x:1,y,[::1]:3?cert=": "a@b t [x:1 y:7878 [::1]:3]",
		"aurex://a:t@x:1,?cert=":              "bad",
		"aurex://a:t@?cert=":                  "bad",
		"aurex://@x?cert=":                    "bad",
		"aurex://a:t@x:1/?cert=":              "a t [x:1]",
		"http://a:t@x:1?cert=":                "bad",
	} {
		a, err := parseAddress(in + cert)
		got := fmt.Sprint(a.user, " ", a.token, " ", a.hosts)
		if err != nil {
			got = "bad"
			if strings.Contains(err.Error(), "tok") || strings.Contains(err.Error(), ":t@") {
				t.Error("shows the token:", err)
			}
		}
		if got != want {
			t.Errorf("%s: %s, want %s (%v)", in, got, want, err)
		}
	}
	if a, err := parseAddress(address("a b@c", "s", []string{"h:1", "i:2"}, cert)); err != nil || a.user != "a b@c" || len(a.hosts) != 2 {
		t.Error(a, err)
	}
}
