package engine

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/vfs"
)

// link follows db into c until the connection is cut, which stop does.
func link(db *DB, c *Copy, note func(Batch)) (stop func(), ended chan error) {
	a, b := net.Pipe()
	ended = make(chan error, 1)
	var fed sync.WaitGroup
	fed.Go(func() {
		db.Feed(a, a, func(uint64) error { return nil })
		a.Close()
	})
	go func() {
		err := c.Follow(b, b, note)
		b.Close()
		fed.Wait()
		ended <- err
	}()
	return func() { b.Close() }, ended
}

// catchUp follows until the copy has everything, and returns how many pages that took.
func catchUp(t testing.TB, db *DB, c *Copy) int {
	t.Helper()
	pages, stop := 0, func() {}
	want := db.LastTx()
	ready := make(chan struct{})
	stop, ended := link(db, c, func(b Batch) {
		<-ready
		pages += b.Pages
		if b.Tx >= want {
			stop()
		}
	})
	close(ready)
	if err := <-ended; !errors.Is(err, ErrFeedLost) {
		t.Fatal(err)
	}
	return pages
}

// pairs changes the same keys of two collections in each transaction, and frees pages.
func pairs(t testing.TB, db *DB, n int) {
	must(t, db.Update(func(tx *Tx) error {
		for _, name := range []string{"a", "b"} {
			if n%7 == 6 {
				must(t, tx.DropCollection(name))
			}
			c, err := tx.Collection(name)
			if errors.Is(err, ErrNoCollection) {
				c, err = tx.CreateCollection(name)
			}
			must(t, err)
			for i := range 30 {
				must(t, c.Put(fmt.Append(nil, (n*7+i)%900), fmt.Append(nil, n, bytes.Repeat([]byte{'x'}, 100))))
			}
		}
		return nil
	}))
}

// whole checks that a database is as it was after some transaction, and returns its contents.
func whole(t testing.TB, db *DB) model {
	t.Helper()
	check(t, db)
	var a, b model
	must(t, db.View(func(tx *Tx) (err error) {
		if a, err = dump(tx, "a"); err == nil {
			b, err = dump(tx, "b")
		}
		return err
	}))
	if !same(a, b) {
		t.Fatal("the copy mixes two states")
	}
	return a
}

func openCopy(t testing.TB, dir string, o Options) *Copy {
	t.Helper()
	c, err := OpenCopy(dir, o)
	must(t, err)
	return c
}

func promoted(t testing.TB, dir string, o Options) *DB {
	t.Helper()
	must(t, Promote(dir, o))
	db, err := Open(dir, o)
	must(t, err)
	return db
}

// Connections are cut at random while others write.
func TestCopyFollows(t *testing.T) {
	key, other := bytes.Repeat([]byte{1}, vfs.KeySize), bytes.Repeat([]byte{2}, vfs.KeySize)
	for name, keys := range map[string][2][]byte{"plain": {}, "encrypted": {key, other}} {
		t.Run(name, func(t *testing.T) {
			rng, crash := rand.New(rand.NewSource(1)), rand.New(rand.NewSource(2)) // for two goroutines
			db := openMem(t, vfs.NewMem(), Options{PageSize: 4096, CachePages: 16, CheckpointBytes: 200 << 10, Key: keys[0]})
			o := Options{FS: vfs.NewMem(), CheckpointBytes: 300 << 10, Key: keys[1]}
			stop := make(chan struct{})
			var wg sync.WaitGroup
			wg.Go(func() {
				for n := 0; ; n++ {
					select {
					case <-stop:
						return
					default:
						pairs(t, db, n)
					}
				}
			})
			// What is on the copy's disk after a batch, before connecting again could repair it.
			look := func() model {
				lo := o
				lo.FS = o.FS.(*vfs.MemFS).AfterCrash(crash)
				d := promoted(t, "/copy", lo)
				defer d.Close()
				return whole(t, d)
			}
			batches, longer := 0, time.Duration(0)
			for batches < 40 {
				before := batches
				c := openCopy(t, "/copy", o)
				cut, ended := link(db, c, func(Batch) {
					if batches++; batches%4 == 0 {
						look()
					}
				})
				time.Sleep(time.Duration(rng.Intn(8000))*time.Microsecond + longer)
				cut()
				if err := <-ended; !errors.Is(err, ErrFeedLost) {
					t.Fatal(err)
				}
				must(t, c.Close())
				if batches == before { // cut too early, as slow computers need longer
					longer += time.Millisecond
				}
			}
			// The writing ends while it is connected, and all of it must arrive.
			c := openCopy(t, "/copy", o)
			latest := make(chan uint64, 1000)
			cut, ended := link(db, c, func(b Batch) {
				select {
				case latest <- b.Tx:
				default:
				}
			})
			time.Sleep(30 * time.Millisecond)
			close(stop)
			wg.Wait()
			late := time.After(10 * time.Second)
			for tx := uint64(0); tx < db.LastTx(); {
				select {
				case tx = <-latest:
				case <-late:
					t.Fatalf("got up to transaction %d of %d", tx, db.LastTx())
				}
			}
			if !same(look(), whole(t, db)) {
				t.Fatal("something did not arrive")
			}
			cut()
			<-ended
			must(t, c.Close())
			c = openCopy(t, "/copy", o)
			catchUp(t, db, c)
			if n := catchUp(t, db, c2(t, &c, o)); n != 0 {
				t.Errorf("sent %d pages again", n)
			}
			must(t, c.Close())
			if _, err := Open("/copy", o); !errors.Is(err, ErrCopy) {
				t.Fatal("opened a copy that follows:", err)
			}
			to := promoted(t, "/copy", o)
			if !same(whole(t, to), whole(t, db)) {
				t.Fatal("the copy differs")
			}
			pairs(t, to, 1) // it works like any other
			whole(t, to)
			must(t, to.Close())
			if _, err := OpenCopy("/copy", o); !errors.Is(err, ErrNotCopy) {
				t.Fatal("would replace a database:", err)
			}
			if len(db.feeds.all) != 0 {
				t.Error("feeds are left")
			}
			must(t, db.Close())
		})
	}
}

// c2 opens a copy again.
func c2(t testing.TB, c **Copy, o Options) *Copy {
	must(t, (*c).Close())
	*c = openCopy(t, "/copy", o)
	return *c
}

// The power of the copy's computer is cut at every operation on its disk.
func TestCopyCrashes(t *testing.T) {
	db := openMem(t, vfs.NewMem(), Options{PageSize: 4096})
	defer db.Close()
	n := 0
	run := func(o Options) error { // three batches, on two connections
		for range 2 {
			c, err := OpenCopy("/copy", o)
			if err != nil {
				return err
			}
			var stop func()
			ready, batches := make(chan struct{}), 0
			stop, ended := link(db, c, func(Batch) {
				<-ready
				if batches++; batches == 2 {
					stop()
					return
				}
				pairs(t, db, n)
				n++
			})
			close(ready)
			err = <-ended
			if cerr := c.Close(); !errors.Is(err, ErrFeedLost) || cerr != nil {
				return errors.Join(err, cerr)
			}
		}
		return nil
	}
	pairs(t, db, 0)
	probe := vfs.NewMem()
	o := Options{FS: probe, CheckpointBytes: 20 << 10}
	must(t, run(o))
	total, usable, partial := probe.Ops(), 0, 0
	for at := 1; at <= total; at++ {
		for v := range int64(3) {
			fs := vfs.NewMem()
			fs.CrashAt(at)
			o.FS = fs
			run(o)
			rng := rand.New(rand.NewSource(int64(at)<<8 | v))
			fs = fs.AfterCrash(rng)
			o.FS = fs
			// What is there must be a state that the database had, or refused.
			look := fs.AfterCrash(rng)
			lo := Options{FS: look}
			if err := Promote("/copy", lo); err == nil {
				d, err := Open("/copy", lo)
				must(t, err)
				whole(t, d)
				must(t, d.Close())
				usable++
			} else {
				partial++
			}
			c, err := OpenCopy("/copy", o)
			if err != nil {
				t.Fatalf("crash at %d of %d: %v", at, total, err)
			}
			catchUp(t, db, c)
			must(t, c.Close())
			d := promoted(t, "/copy", o)
			if !same(whole(t, d), whole(t, db)) {
				t.Fatalf("crash at %d of %d: the copy differs", at, total)
			}
			must(t, d.Close())
		}
	}
	if usable == 0 || partial == 0 {
		t.Errorf("%d usable, %d not", usable, partial)
	}
}

// Whatever happens to either side, connecting again makes them the same.
func TestCopyRepairs(t *testing.T) {
	fs, cfs := vfs.NewMem(), vfs.NewMem()
	so, o := Options{FS: fs, PageSize: 4096}, Options{FS: cfs}
	db, err := Open("/db", so)
	must(t, err)
	for n := range 30 {
		pairs(t, db, n)
	}
	must(t, db.View(func(tx *Tx) error { _, err := tx.Backup("/old", nil); return err }))
	c := openCopy(t, "/copy", o)
	sync := func(what string) int {
		t.Helper()
		pages := catchUp(t, db, c)
		c2(t, &c, o)
		h := make([]bool, 0)
		must(t, db.View(func(tx *Tx) error {
			meta, err := pager{tx}.Page(0)
			for id := range le.Uint64(meta[metaPages:]) {
				p, perr := pager{tx}.Page(page.ID(id))
				q, qerr := c.db.file.Read(page.ID(id))
				if err = errors.Join(err, perr, qerr); err != nil || !bytes.Equal(p, q) {
					h = append(h, false)
				}
			}
			return err
		}))
		if len(h) > 0 {
			t.Fatalf("%s: %d pages differ", what, len(h))
		}
		return pages
	}
	all := sync("first")
	must(t, c.Close())
	cfs.Corrupt("/copy/data.aurex", 5*4096+100)
	c = openCopy(t, "/copy", o)
	if n := sync("damage"); n != 1 || all < 20 {
		t.Errorf("sent %d of %d pages to repair one", n, all)
	}
	pairs(t, db, 40)
	must(t, db.Close())
	db, err = Open("/db", so)
	must(t, err)
	if n := sync("restart"); n == 0 || n >= all {
		t.Errorf("sent %d of %d pages after one change", n, all)
	}
	must(t, db.Close())
	_, _, err = Compact("/db", so)
	must(t, err)
	db, err = Open("/db", so)
	must(t, err)
	sync("compact")
	must(t, db.Close())
	so.PageSize = 0
	db, err = Open("/old", so) // a backup in place of the database
	must(t, err)
	pairs(t, db, 50)
	sync("restore")
	must(t, db.Close())
	must(t, c.Close())
}

func TestCopyRefuses(t *testing.T) {
	key := bytes.Repeat([]byte{1}, vfs.KeySize)
	db := openMem(t, vfs.NewMem(), Options{Key: key})
	defer db.Close()
	fs := vfs.NewMem()
	c := openCopy(t, "/copy", Options{FS: fs})
	_, ended := link(db, c, nil)
	if err := <-ended; err == nil || errors.Is(err, ErrFeedLost) {
		t.Fatal("an encrypted database was copied without a key:", err)
	}
	must(t, c.Close())
	if err := Promote("/copy", Options{FS: fs}); err == nil {
		t.Fatal("promoted an empty copy")
	}
	if _, err := Open("/copy", Options{FS: fs}); !errors.Is(err, ErrCopy) {
		t.Fatal(err)
	}
	other := openMem(t, fs, Options{})
	must(t, other.Close())
	if _, err := OpenCopy("/db", Options{FS: fs}); !errors.Is(err, ErrNotCopy) {
		t.Fatal(err)
	}
	if err := Promote("/db", Options{FS: fs}); err == nil {
		t.Fatal("promoted what is not a copy")
	}
	again, err := Open("/db", Options{FS: fs})
	must(t, err)
	must(t, again.Close())
}

// A page can change again between the moment that a batch shows and its being sent.
func TestFeedKeepsLaterChanges(t *testing.T) {
	f := &feed{changed: map[page.ID]uint64{}, ready: make(chan struct{}, 1)}
	fs := feeds{all: map[*feed]bool{f: true}}
	fs.tell([]page.ID{1, 2}, 4)
	fs.tell([]page.ID{2, 3}, 5)
	if len(f.ready) != 0 {
		t.Error("woken before the changes can be seen")
	}
	if fs.wake(); len(f.ready) != 1 {
		t.Error("not woken")
	}
	if got := f.take(4); len(got) != 3 {
		t.Error("as of 4:", got)
	}
	if got := f.take(5); len(got) != 2 || got[0] != 2 || got[1] != 3 {
		t.Error("as of 5:", got)
	}
	if got := f.take(5); len(got) != 0 {
		t.Error("again:", got)
	}
}

// However the last commits fall, the copy gets them without waiting for another.
func TestCopyGetsTheLastChange(t *testing.T) {
	db := openMem(t, vfs.NewMem(), Options{PageSize: 4096})
	defer db.Close()
	pairs(t, db, 0)
	c := openCopy(t, "/copy", Options{FS: vfs.NewMem()})
	got := make(chan uint64, 10_000)
	cut, ended := link(db, c, func(b Batch) { got <- b.Tx })
	late := time.After(30 * time.Second)
	for round := range 300 {
		for n := range 1 + round%4 {
			pairs(t, db, round+n)
		}
		for tx := uint64(0); tx < db.LastTx(); {
			select {
			case tx = <-got:
			case <-late:
				t.Fatalf("round %d: got up to transaction %d of %d", round, tx, db.LastTx())
			}
		}
	}
	cut()
	<-ended
	must(t, c.Close())
}

// A commit must tell the feeds before anyone can see it, or a batch could lack part of it.
func TestFeedIsToldFirst(t *testing.T) {
	db := openMem(t, vfs.NewMem(), Options{PageSize: 4096})
	defer db.Close()
	f := &feed{changed: map[page.ID]uint64{}, ready: make(chan struct{}, 1)}
	db.feeds.all = map[*feed]bool{f: true}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			default:
				pairs(t, db, n)
			}
		}
	})
	last := db.LastTx()
	for seen := 0; seen < 300; {
		now := db.LastTx()
		if now == last {
			continue
		}
		last = now
		seen++
		f.mu.Lock()
		told := uint64(0)
		for _, tx := range f.changed {
			told = max(told, tx)
		}
		f.mu.Unlock()
		if told < now {
			t.Errorf("transaction %d was visible when only %d had been told", now, told)
			break
		}
	}
	close(stop)
	wg.Wait()
}

func TestCopyChecksPages(t *testing.T) {
	c := openCopy(t, "/copy", Options{FS: vfs.NewMem()})
	defer c.Close()
	p := page.New(4096, 0, page.Meta)
	p.Seal()
	p[100]++
	if _, err := c.save(bytes.NewReader(append([]byte{feedPage}, p...)), 4096, true); !errors.Is(err, ErrCorrupt) {
		t.Error("took a damaged page:", err)
	}
	if err := func() error { _, err := c.save(bytes.NewReader([]byte{feedPage, 1, 2}), 4096, true); return err }(); !errors.Is(err, ErrFeedLost) {
		t.Error("took part of a page:", err)
	}
}

func put(db *DB, key string) error {
	return db.Update(func(tx *Tx) error {
		c, err := tx.Collection("a")
		if err != nil {
			return err
		}
		return c.Put([]byte(key), []byte("x"))
	})
}

func has(t testing.TB, db *DB, key string) bool {
	t.Helper()
	found := false
	must(t, db.View(func(tx *Tx) error {
		c, err := tx.Collection("a")
		must(t, err)
		_, err = c.Get([]byte(key))
		if found = err == nil; errors.Is(err, ErrNotFound) {
			err = nil
		}
		return err
	}))
	return found
}

func TestCommitsWaitForCopies(t *testing.T) {
	db := openMem(t, vfs.NewMem(), Options{PageSize: 4096})
	pairs(t, db, 0)
	db.RequireCopies(2, 20*time.Second)
	if err := put(db, "none"); !errors.Is(err, ErrFewCopies) || has(t, db, "none") {
		t.Fatal(err)
	}
	must(t, db.Update(func(*Tx) error { return nil })) // changes nothing

	var disks [2]*vfs.MemFS
	var cuts [2]func()
	var ends [2]chan error
	var copies [2]*Copy
	joined := make(chan bool, 100_000)
	for i := range disks {
		disks[i] = vfs.NewMem()
		copies[i] = openCopy(t, "/copy", Options{FS: disks[i]})
		cuts[i], ends[i] = link(db, copies[i], func(Batch) { joined <- true })
		<-joined
		if i == 0 {
			if err := put(db, "one"); !errors.Is(err, ErrFewCopies) || has(t, db, "one") {
				t.Fatal(err)
			}
		}
	}
	for db.feeds.enough() != nil { // the last answer is on its way
		time.Sleep(time.Millisecond)
	}
	// What has been answered as saved is on both disks at once, with nothing more to wait for.
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			rng := rand.New(rand.NewSource(int64(w)))
			for n := range 12 {
				key := fmt.Sprint("w", w, "-", n)
				if err := put(db, key); err != nil {
					t.Error(err)
					return
				}
				o := Options{FS: disks[n%2].AfterCrash(rng)}
				d := promoted(t, "/copy", o)
				if !has(t, d, key) {
					t.Errorf("%s was answered as saved, but is not on a copy", key)
				}
				must(t, d.Close())
			}
		})
	}
	wg.Wait()

	cuts[1]()
	<-ends[1]
	if err := put(db, "left"); !errors.Is(err, ErrFewCopies) || has(t, db, "left") {
		t.Fatal(err)
	}
	cuts[0]()
	<-ends[0]
	must(t, copies[0].Close())
	must(t, copies[1].Close())
	must(t, db.Close())
}

func TestUnconfirmedCommitsStay(t *testing.T) {
	db := openMem(t, vfs.NewMem(), Options{PageSize: 4096})
	pairs(t, db, 0)
	// A copy that is connected and says nothing more.
	db.feeds.all = map[*feed]bool{{changed: map[page.ID]uint64{}, ready: make(chan struct{}, 1), joined: true, confirmed: 1}: true}
	db.RequireCopies(1, 50*time.Millisecond)
	if err := put(db, "late"); !errors.Is(err, ErrUnconfirmed) || !has(t, db, "late") {
		t.Fatal(err)
	}
	// Closing does not wait for it.
	db.RequireCopies(1, time.Hour)
	ended := make(chan error, 1)
	go func() { ended <- put(db, "closing") }()
	for !has(t, db, "closing") {
		time.Sleep(time.Millisecond)
	}
	must(t, db.Close())
	if err := <-ended; !errors.Is(err, ErrUnconfirmed) {
		t.Fatal(err)
	}
}

func TestPositions(t *testing.T) {
	fs, o := vfs.NewMem(), Options{PageSize: 4096, Cluster: true, Term: 3}
	o.FS = fs
	mark := func(fs vfs.FS) {
		f, err := fs.Create("/copy/" + ClusterName)
		must(t, err)
		must(t, f.Close())
	}
	if _, err := Open("/copy", o); err == nil {
		t.Fatal("opened a folder that is in no cluster")
	}
	mark(fs)
	if _, err := Open("/copy", Options{FS: fs}); !errors.Is(err, ErrCluster) {
		t.Fatal(err)
	}
	db, err := Open("/copy", o)
	must(t, err)
	pairs(t, db, 0)
	pairs(t, db, 1)
	must(t, db.View(func(*Tx) error { return nil }))
	want, err := db.Position()
	must(t, err)
	if want != (Position{3, 2}) || !(Position{2, 9}).Less(want) || want.Less(Position{3, 2}) || !want.Less(Position{3, 3}) {
		t.Fatal(want)
	}

	cfs := vfs.NewMem()
	mark(cfs)
	co := Options{FS: cfs, Cluster: true}
	c := openCopy(t, "/copy", co)
	var got Position
	refuse := false
	refused := errors.New("no")
	c.Confirming = func(p Position) error {
		if refuse {
			return refused
		}
		got = p
		return nil
	}
	catchUp(t, db, c)
	if got != want {
		t.Fatal("first copy:", got)
	}
	pairs(t, db, 2)
	catchUp(t, db, c)
	if got != (Position{3, 3}) {
		t.Fatal("next:", got)
	}
	// What is not confirmed is saved all the same, whether it is small or goes through the log.
	refuse = true
	for i, n := range []int{1, 10_000} {
		must(t, db.Update(func(tx *Tx) error {
			for _, name := range []string{"a", "b"} {
				c, err := tx.Collection(name)
				must(t, err)
				for i := range n {
					must(t, c.Put(fmt.Append(nil, "big", i), bytes.Repeat([]byte{1}, 4000)))
				}
			}
			return nil
		}))
		stop, ended := link(db, c, nil)
		if err := <-ended; !errors.Is(err, refused) {
			t.Fatal(err)
		}
		stop()
		if at, err := c.Position(); err != nil || at != (Position{3, uint64(4 + i)}) || got != (Position{3, 3}) {
			t.Fatal(at, got, err)
		}
		whole(t, c.DB())
	}
	refuse = false
	catchUp(t, db, c)
	must(t, c.Close())
	// The copy can lead next, in place.
	co.Term = 4
	next, err := Open("/copy", co)
	must(t, err)
	pairs(t, next, 3)
	if at, err := next.Position(); err != nil || at != (Position{4, 6}) {
		t.Fatal(at, err)
	}
	must(t, next.Close())
	must(t, db.Close())
}
