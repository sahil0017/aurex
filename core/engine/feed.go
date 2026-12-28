package engine

import (
	"compress/flate"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/sahil0017/aurex/core/buffer"
	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/storage"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/core/wal"
)

// A copy follows a database by receiving the pages that change. Each batch is what one read
// transaction sees, so it takes the copy from one committed state to a later one, however
// many commits there were between them. The next batch waits until the last is on the copy's
// disk. So a slow copy gets fewer, larger batches, and never delays a commit.
//
// The database sends, compressed:
//
//	"AUREXCPY" | u32 version | u32 page size | u8 whether it is encrypted on its disk
//	then for each batch: (u8 1 | page or u8 2)... | u8 0 | u64 transaction | i64 time in ms
//
// The copy first sends the hashes of the pages it has, and gets those that differ:
//
//	u32 page size, or 0 if it is new | u64 how many | 16 bytes for each
//	then for each batch, once it is durable: u64 transaction
//
// Comparing everything on each connection costs a read of both files. In return it needs
// no memory of what a copy has received, and is right whatever happened to either meanwhile.
const (
	feedMagic   = "AUREXCPY"
	feedVersion = 1
	feedHeader  = 17
	feedPage    = 1
	feedEnd     = 0
	feedAlive   = 2 // nothing yet, while the pages are compared
	aliveEvery  = 250 * time.Millisecond

	// copyName is a file that marks a folder as a copy, which only Copy may change.
	copyName = "COPY"
	// ClusterName is a file that marks a folder as belonging to a cluster.
	ClusterName = "CLUSTER"
	copyText    = "This folder is a copy that follows an AUREX database. To use it by itself, run: aurex-cli -db FOLDER promote\n"
)

var (
	ErrCopy = errors.New("this is a copy that follows another database; to use it by itself, run: aurex-cli -db FOLDER promote")
	// ErrFollows is for attempts to change a copy.
	ErrFollows = errors.New("this is a copy that follows another database, so it can only be read; make changes there")
	ErrCluster = errors.New("this folder belongs to a cluster; use it with: aurex-cli -db FOLDER serve")
	ErrNotCopy = errors.New("the folder holds something other than a copy, so nothing was written")
	// ErrFewCopies means that nothing was saved.
	ErrFewCopies = errors.New("nothing was saved, as too few copies are connected and up to date")
	// ErrUnconfirmed comes after a transaction has been saved and can be seen.
	ErrUnconfirmed = errors.New("this was saved here, but too few copies confirmed it in time, so do not run it again; it reaches them when they connect, and is lost only if this database is lost first")
	ErrFeedLost    = errors.New("lost the connection between the database and its copy")
)

type pageHash [16]byte

func hashPage(p page.Page) pageHash {
	sum := sha256.Sum256(p)
	return pageHash(sum[:16])
}

// feed is what has changed since a copy was last sent anything.
type feed struct {
	mu      sync.Mutex
	changed map[page.ID]uint64 // the latest transaction that changed each page
	ready   chan struct{}

	// Under the lock of feeds. A copy counts once it has had everything for the first time.
	joined    bool
	confirmed uint64
}

type feeds struct {
	mu  sync.Mutex
	all map[*feed]bool

	resigned bool
	need     int // copies that must confirm each commit
	patience time.Duration
	news     chan struct{} // closed when a copy confirms something, if anyone waits
}

// RequireCopies makes each commit from now on wait until n copies have saved it too. With
// fewer connected, commits fail with ErrFewCopies. After waiting for the given time they
// return ErrUnconfirmed. Readers can see a transaction before it is confirmed.
func (db *DB) RequireCopies(n int, patience time.Duration) {
	db.feeds.mu.Lock()
	defer db.feeds.mu.Unlock()
	db.feeds.need, db.feeds.patience = n, patience
}

// Resign makes all commits fail from now on, including those waiting for copies.
func (db *DB) Resign() {
	db.feeds.mu.Lock()
	defer db.feeds.mu.Unlock()
	db.feeds.resigned = true
	db.feeds.tellWaiting()
}

// Stamp commits nothing but a new position, which begins a leader's term.
func (db *DB) Stamp() error {
	return db.Update(func(tx *Tx) error { _, err := pager{tx}.Mut(0); return err })
}

// Copies is how many follow, and have had everything at least once.
func (db *DB) Copies() int {
	db.feeds.mu.Lock()
	defer db.feeds.mu.Unlock()
	return db.feeds.have(0)
}

// RequiredCopies is what RequireCopies set.
func (db *DB) RequiredCopies() int {
	db.feeds.mu.Lock()
	defer db.feeds.mu.Unlock()
	return db.feeds.need
}

// have counts the copies that have saved a transaction. The lock must be held.
func (fs *feeds) have(tx uint64) int {
	n := 0
	for f := range fs.all {
		if f.joined && f.confirmed >= tx {
			n++
		}
	}
	return n
}

// enough returns an error if a commit could not be confirmed.
func (fs *feeds) enough() error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.resigned {
		return fmt.Errorf("%w: this server no longer leads", ErrFewCopies)
	}
	if n := fs.have(0); n < fs.need {
		return fmt.Errorf("%w: %d of %d", ErrFewCopies, n, fs.need)
	}
	return nil
}

func (fs *feeds) confirm(f *feed, tx uint64) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	f.joined, f.confirmed = true, tx
	fs.tellWaiting()
}

// tellWaiting makes those in wait look again. The lock must be held.
func (fs *feeds) tellWaiting() {
	if fs.news != nil {
		close(fs.news)
		fs.news = nil
	}
}

// wait returns once enough copies have saved a transaction, or it has taken too long.
func (fs *feeds) wait(tx uint64, closed func() bool) error {
	var late <-chan time.Time
	for {
		fs.mu.Lock()
		if fs.resigned {
			fs.mu.Unlock()
			return ErrUnconfirmed
		}
		if fs.have(tx) >= fs.need {
			fs.mu.Unlock()
			return nil
		}
		if fs.news == nil {
			fs.news = make(chan struct{})
		}
		news, patience := fs.news, fs.patience
		fs.mu.Unlock()
		if closed() {
			return ErrUnconfirmed
		}
		if late == nil {
			late = time.After(patience)
		}
		select {
		case <-news:
		case <-late:
			return ErrUnconfirmed
		}
	}
}

// tell is called by a commit before readers can see it, so that no batch can show it without
// its pages being known.
func (fs *feeds) tell(ids []page.ID, tx uint64) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for f := range fs.all {
		f.mu.Lock()
		for _, id := range ids {
			f.changed[id] = tx
		}
		f.mu.Unlock()
	}
}

// wake is called once readers can see the commit. Any earlier, and a batch could be sent
// without it, after which nothing would say that there is more.
func (fs *feeds) wake() {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for f := range fs.all {
		select {
		case f.ready <- struct{}{}:
		default:
		}
	}
}

// take returns the pages that may have changed up to a transaction. One that changed later
// may also have changed before, so it is both returned and kept for next time.
func (f *feed) take(tx uint64) []page.ID {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := slices.Sorted(maps.Keys(f.changed))
	maps.DeleteFunc(f.changed, func(_ page.ID, last uint64) bool { return last <= tx })
	return ids
}

// LastTx is the number of the last transaction that readers see.
func (db *DB) LastTx() uint64 { return db.snaps.current.Load() }

// Feed keeps a copy up to date until the connection to it ends or note returns an error.
// note is called before each batch, and after it with the transaction that the copy has
// confirmed. When Feed returns, the caller must close from. Close the connection before the
// database.
func (db *DB) Feed(from io.Reader, to io.Writer, note func(confirmed uint64) error) error {
	return db.FeedEvery(0, from, to, note)
}

// FeedEvery is Feed, except that it also sends an empty batch when nothing has happened for a
// time, by which each side can tell that the other is there.
func (db *DB) FeedEvery(quiet time.Duration, from io.Reader, to io.Writer, note func(confirmed uint64) error) error {
	f := &feed{changed: map[page.ID]uint64{}, ready: make(chan struct{}, 1)}
	// Not during a commit, which might already have told the others and not yet be visible.
	db.writer.Lock()
	err := db.usable()
	if err == nil && db.follows {
		err = errors.New("this is itself a copy; follow the database that it follows")
	}
	if err == nil {
		db.feeds.mu.Lock()
		if db.feeds.all == nil {
			db.feeds.all = map[*feed]bool{}
		}
		db.feeds.all[f] = true
		db.feeds.mu.Unlock()
	}
	db.writer.Unlock()
	if err != nil {
		return err
	}
	defer func() {
		db.feeds.mu.Lock()
		delete(db.feeds.all, f)
		db.feeds.mu.Unlock()
	}()

	z, err := flate.NewWriter(to, flate.BestSpeed)
	if err != nil {
		return err
	}
	size := db.file.PageSize()
	h := le.AppendUint32([]byte(feedMagic), feedVersion)
	h = le.AppendUint32(h, uint32(size))
	h = append(h, 0)
	if len(db.opts.Key) > 0 {
		h[len(h)-1] = 1
	}
	if _, err := z.Write(h); err != nil {
		return err
	}
	if err := z.Flush(); err != nil {
		return err
	}
	has, err := readHashes(from, size)
	if err != nil {
		return err
	}

	type answer struct {
		tx  uint64
		err error
	}
	answers, done := make(chan answer), make(chan struct{})
	defer close(done)
	go func() {
		for {
			var b [8]byte
			_, err := io.ReadFull(from, b[:])
			select {
			case answers <- answer{le.Uint64(b[:]), err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	confirmed := uint64(0)
	for first := true; ; first = false {
		if err := note(confirmed); err != nil {
			return err
		}
		sent, err := db.sendBatch(z, f, first, has)
		if err != nil {
			return err
		}
		has = nil
		a := <-answers
		if a.err != nil {
			return a.err
		}
		if a.tx != sent {
			return fmt.Errorf("the copy confirmed transaction %d, not %d", a.tx, sent)
		}
		confirmed = sent
		db.feeds.confirm(f, sent)
		if err := note(confirmed); err != nil {
			return err
		}
		var beat <-chan time.Time
		if quiet > 0 {
			beat = time.After(quiet)
		}
		select {
		case <-f.ready:
		case <-beat:
		case a := <-answers:
			return errors.Join(errors.New("the copy ended"), a.err)
		}
	}
}

// sendBatch sends the pages that changed, or, the first time, those the copy does not have.
func (db *DB) sendBatch(z *flate.Writer, f *feed, first bool, has []pageHash) (uint64, error) {
	tx, err := db.Begin(false)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // before the copy has saved it, so as not to keep old pages for long
	at := time.Now()
	meta, err := pager{tx}.Page(0)
	if err != nil {
		return 0, err
	}
	pages := le.Uint64(meta[metaPages:])
	send := func(id page.ID) error {
		p, err := pager{tx}.Page(id)
		if err != nil || uint64(id) < uint64(len(has)) && hashPage(p) == has[id] {
			return err
		}
		if _, err := z.Write([]byte{feedPage}); err != nil {
			return err
		}
		_, err = z.Write(p)
		return err
	}
	changed := f.take(tx.snapTx)
	if first {
		last := time.Now()
		for id := range pages {
			if id%64 == 0 && time.Since(last) > aliveEvery {
				if _, err := z.Write([]byte{feedAlive}); err != nil {
					return 0, err
				}
				if err := z.Flush(); err != nil {
					return 0, err
				}
				last = time.Now()
			}
			if err := send(page.ID(id)); err != nil {
				return 0, err
			}
		}
	} else {
		for _, id := range changed {
			if uint64(id) >= pages { // made since
				continue
			}
			if err := send(id); err != nil {
				return 0, err
			}
		}
	}
	end := le.AppendUint64([]byte{feedEnd}, tx.snapTx)
	if _, err := z.Write(le.AppendUint64(end, uint64(at.UnixMilli()))); err != nil {
		return 0, err
	}
	return tx.snapTx, z.Flush()
}

func readHashes(from io.Reader, size int) ([]pageHash, error) {
	h := make([]byte, 12)
	if _, err := io.ReadFull(from, h); err != nil {
		return nil, err
	}
	if n := le.Uint32(h); n != 0 && n != uint32(size) {
		return nil, fmt.Errorf("the copy uses page size %d, not %d", n, size)
	}
	var out []pageHash // grows as they arrive, whatever number was claimed
	for range le.Uint64(h[4:]) {
		var p pageHash
		if _, err := io.ReadFull(from, p[:]); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// Copy is a folder that follows a database elsewhere. It is always as the database was at
// some moment, whenever it is interrupted.
type Copy struct {
	db *DB // whose file is nil until the copy is complete

	// Now and then everything is replaced at once, for which there must be no readers. Gate,
	// if set, is locked meanwhile, and should keep new ones from starting. Reset, if set, is
	// called before they start again, to forget what was worked out from earlier states, as
	// the present one need not follow from them.
	Gate  sync.Locker
	Reset func()

	// Confirming, if set, is called when a batch is durable, before saying so. With an error,
	// Follow ends without saying so.
	Confirming func(Position) error
}

// Position is that of the last batch. Do not call it while Follow runs.
func (c *Copy) Position() (Position, error) {
	if c.db.file == nil {
		return Position{}, nil
	}
	return c.db.Position()
}

// DB gives read access to the copy, at any time from when it is complete until it is closed.
// Before that it is nil.
func (c *Copy) DB() *DB {
	if c.db.file == nil {
		return nil
	}
	return c.db
}

// OpenCopy opens a copy, or starts one in a folder that is empty or does not exist. The key
// encrypts it, and need not be that of the database it follows.
func OpenCopy(dir string, opts Options) (*Copy, error) {
	if opts.FS == nil {
		opts.FS = vfs.OS{}
	}
	if opts.CheckpointBytes <= 0 {
		opts.CheckpointBytes = 64 << 20
	}
	if opts.CachePages <= 0 {
		opts.CachePages = 4096
	}
	files, err := withKey(opts.FS, opts.Key)
	if err != nil {
		return nil, err
	}
	db := &DB{store: &store{base: opts.FS, fs: files, dir: dir, opts: opts, follows: true}}
	if err := files.MkdirAll(dir); err != nil {
		return nil, err
	}
	// Look before locking, which would leave a file in a folder that is not ours.
	if _, err := db.isCopy(); err != nil {
		return nil, err
	}
	if db.lock, err = files.Lock(filepath.Join(dir, lockName)); err != nil {
		return nil, err
	}
	if err := db.openCopy(); err != nil {
		if db.file != nil {
			db.file.Close()
		}
		return nil, errors.Join(fmt.Errorf("open %s: %w", dir, err), db.lock.Close())
	}
	return &Copy{db: db}, nil
}

// isCopy reports whether the folder is a copy. It is an error if it is anything else but empty.
func (db *DB) isCopy() (bool, error) {
	names, err := db.fs.List(db.dir)
	if err != nil {
		return false, err
	}
	if slices.Contains(names, copyName) || db.opts.Cluster && slices.Contains(names, ClusterName) {
		return true, nil
	}
	for _, n := range names {
		if n != lockName {
			return false, fmt.Errorf("%s: %w", db.dir, ErrNotCopy)
		}
	}
	return false, nil
}

func (db *DB) openCopy() error {
	marked, err := db.isCopy()
	if err != nil {
		return err
	}
	if !marked {
		if err := db.markCopy(); err != nil {
			return err
		}
	}
	if err := db.fs.MkdirAll(filepath.Join(db.dir, walName)); err != nil {
		return err
	}
	names, err := db.fs.List(db.dir)
	if err != nil || !slices.Contains(names, dataName) {
		return err
	}
	f, err := db.fs.Open(filepath.Join(db.dir, dataName))
	if err != nil {
		return err
	}
	size, err := readPageSize(f)
	if err != nil {
		f.Close()
		return err
	}
	db.file = storage.New(f, size)
	if err := db.recover(); err != nil {
		return err
	}
	db.ready()
	return db.refreshCatalogCache(db.LastTx())
}

func (db *DB) markCopy() error {
	f, err := db.base.Create(filepath.Join(db.dir, copyName))
	if err != nil {
		return err
	}
	_, err = f.WriteAt([]byte(copyText), 0)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return db.base.SyncDir(db.dir)
}

// Close closes the copy, which can be opened again to go on following. Follow must have
// ended. It waits for readers.
func (c *Copy) Close() error {
	if c.db.file == nil {
		return c.db.lock.Close()
	}
	return c.db.Close()
}

// Promote makes the copy in dir a database of its own, which no longer follows another. It
// also takes a database out of a cluster.
func Promote(dir string, opts Options) error {
	fs := opts.FS
	if fs == nil {
		fs = vfs.OS{}
	}
	names, err := fs.List(dir)
	if err != nil {
		return err
	}
	opts.Cluster = slices.Contains(names, ClusterName)
	if !slices.Contains(names, copyName) && !opts.Cluster {
		return fmt.Errorf("%s is not a copy that follows a database", dir)
	}
	c, err := OpenCopy(dir, opts) // which checks that it can be used, with this key
	if err != nil {
		return err
	}
	if c.db.file == nil {
		return errors.Join(errors.New("the copy has never been complete, so there is nothing to use"), c.Close())
	}
	for _, name := range []string{copyName, ClusterName} {
		if slices.Contains(names, name) {
			err = errors.Join(err, fs.Remove(filepath.Join(dir, name)))
		}
	}
	return errors.Join(err, fs.SyncDir(dir), c.Close())
}

// Batch is what a copy has just saved.
type Batch struct {
	Tx    uint64    // the copy is as the database was after this transaction
	At    time.Time // and at this time, by its clock
	Pages int
}

// Follow receives changes until the connection ends, which gives ErrFeedLost, or something
// else fails. It calls note after saving each batch. After ErrFeedLost it can be called again
// with another connection. After other errors, close the copy.
func (c *Copy) Follow(from io.Reader, to io.Writer, note func(Batch)) error {
	in := flate.NewReader(from)
	h := make([]byte, feedHeader)
	if err := receive(in, h); err != nil {
		return err
	}
	if string(h[:8]) != feedMagic || le.Uint32(h[8:]) != feedVersion {
		return errors.New("the database is of a version of AUREX that this one cannot copy from")
	}
	size := int(le.Uint32(h[12:]))
	if !page.ValidSize(size) {
		return fmt.Errorf("%w: page size %d", ErrCorrupt, size)
	}
	if h[16] != 0 && len(c.db.opts.Key) == 0 {
		return errors.New("the database is encrypted, so its copy needs a key too, which can be another one")
	}
	if c.db.file != nil && c.db.file.PageSize() != size {
		return fmt.Errorf("the database uses page size %d and the copy %d; delete the copy and start again", size, c.db.file.PageSize())
	}
	if c.db.file != nil {
		if err := c.db.Checkpoint(); err != nil { // so that the data file has everything
			return err
		}
	}
	if err := c.sendHashes(to); err != nil {
		return err
	}
	for first := true; ; first = false {
		b, err := c.save(in, size, first)
		if err != nil {
			return err
		}
		if c.Confirming != nil {
			at, err := c.db.Position()
			if err == nil {
				err = c.Confirming(at)
			}
			if err != nil {
				return err
			}
		}
		if _, err := to.Write(le.AppendUint64(nil, b.Tx)); err != nil {
			return fmt.Errorf("%w: %w", ErrFeedLost, err)
		}
		if note != nil {
			note(b)
		}
	}
}

func receive(in io.Reader, b []byte) error {
	if _, err := io.ReadFull(in, b); err != nil {
		return fmt.Errorf("%w: %w", ErrFeedLost, err)
	}
	return nil
}

func (c *Copy) sendHashes(to io.Writer) error {
	var b []byte
	if c.db.file == nil {
		b = make([]byte, 12)
	} else {
		n, err := c.db.file.Size()
		if err != nil {
			return err
		}
		size := c.db.file.PageSize()
		pages := uint64(n) / uint64(size)
		b = le.AppendUint64(le.AppendUint32(nil, uint32(size)), pages)
		for id := range pages {
			var h pageHash // of no page, so that a damaged one is replaced
			p, err := c.db.file.Read(page.ID(id))
			if err == nil {
				h = hashPage(p)
			} else if !errors.Is(err, ErrCorrupt) {
				return err
			}
			// In parts, which show that this is still at work.
			if b = append(b, h[:]...); len(b) >= 64<<10 {
				if _, err := to.Write(b); err != nil {
					return fmt.Errorf("%w: %w", ErrFeedLost, err)
				}
				b = b[:0]
			}
		}
	}
	if _, err := to.Write(b); err != nil {
		return fmt.Errorf("%w: %w", ErrFeedLost, err)
	}
	return nil
}

// heldBytes is how much of a batch is kept in memory. More goes through the log.
const heldBytes = 32 << 20

// save receives a batch and makes it durable, all or nothing. The first on a connection makes
// the copy like the database whatever there was before.
func (c *Copy) save(in io.Reader, size int, first bool) (b Batch, err error) {
	pages := func(yield func(page.Page, error) bool) {
		for {
			var kind [1]byte
			err := receive(in, kind[:])
			if err == nil && kind[0] == feedEnd {
				var end [16]byte
				if err = receive(in, end[:]); err == nil {
					b.Tx, b.At = le.Uint64(end[:]), time.UnixMilli(int64(le.Uint64(end[8:])))
					return
				}
			}
			if err == nil && kind[0] == feedAlive {
				continue
			}
			if err == nil && kind[0] != feedPage {
				err = fmt.Errorf("%w: unexpected data from the database", ErrCorrupt)
			}
			p := make(page.Page, size)
			if err == nil {
				err = receive(in, p)
			}
			if err == nil {
				err = p.Verify(p.ID())
			}
			if err == nil && p.ID() == 0 && le.Uint32(p[metaVersion:]) > metaFormat {
				err = errors.New("the database has a later format than this version of AUREX knows; update AUREX here")
			}
			b.Pages++
			if !yield(p, err) || err != nil {
				return
			}
		}
	}
	if c.db.file == nil {
		return b, c.create(pages, size, &b)
	}
	next, stop := iter.Pull2(pages)
	defer stop()
	var held []page.Page
	for {
		p, err, more := next()
		if err != nil {
			return b, err // and nothing has been written
		}
		if !more {
			return b, c.apply(held, first)
		}
		if held = append(held, p); len(held)*size > heldBytes {
			break
		}
	}
	return b, c.replace(func(yield func(wal.Change, error) bool) {
		for _, p := range held {
			if !yield(wal.Change{New: p}, nil) {
				return
			}
		}
		held = nil
		for {
			p, err, more := next()
			if !more {
				return
			}
			if !yield(wal.Change{New: p}, err) || err != nil {
				return
			}
		}
	})
}

func changesTo(pages []page.Page) iter.Seq2[wal.Change, error] {
	return func(yield func(wal.Change, error) bool) {
		for _, p := range pages {
			if !yield(wal.Change{New: p}, nil) {
				return
			}
		}
	}
}

// apply saves a batch and shows it to new readers, as a commit does. See Tx.Commit.
func (c *Copy) apply(pages []page.Page, first bool) error {
	if len(pages) == 0 {
		return nil
	}
	if first {
		return c.replace(changesTo(pages))
	}
	db := c.db
	db.writer.Lock()
	defer db.writer.Unlock()
	if err := db.usable(); err != nil {
		return err
	}
	meta, err := db.pool.Get(0)
	if err != nil {
		return err
	}
	had := le.Uint64(meta[metaPages:])
	if _, err := db.log.Commit(changesTo(pages)); err != nil {
		return db.fail(err)
	}
	tx := db.log.Position().LastTx
	oldest := db.snaps.oldestForInstall(tx)
	ids := make([]page.ID, len(pages))
	for i, p := range pages {
		ids[i] = p.ID()
		var base page.Page // for those who are reading
		if uint64(p.ID()) < had {
			if base, err = db.pool.Get(p.ID()); err != nil {
				return db.fail(err)
			}
		}
		if err := db.pool.InstallAt(base, p, tx, oldest); err != nil {
			return db.fail(err)
		}
	}
	// What callers have worked out from the collections may be about to change too.
	if err := db.refreshCatalogCache(tx); err != nil {
		return db.fail(err)
	}
	if oldest, older := db.snaps.publish(tx); !older {
		if err := db.pool.PrunePages(ids, oldest); err != nil {
			return db.fail(err)
		}
	}
	if db.log.Size() >= db.opts.CheckpointBytes {
		return db.checkpoint()
	}
	return nil
}

// replace saves a batch that is large, or that may not follow from what the copy was, and
// moves it to the data file while nobody reads.
func (c *Copy) replace(changes iter.Seq2[wal.Change, error]) error {
	db := c.db
	db.writer.Lock()
	defer db.writer.Unlock()
	if err := db.usable(); err != nil {
		return err
	}
	_, lost := db.log.Commit(changes)
	if lost != nil && !errors.Is(lost, ErrFeedLost) {
		return db.fail(lost)
	}
	// After a lost connection the log ends in part of a batch, and recovery leaves that out.
	if c.Gate != nil {
		c.Gate.Lock()
		defer c.Gate.Unlock()
	}
	for !db.snaps.hold() {
		time.Sleep(time.Millisecond)
	}
	defer db.snaps.letGo()
	old := db.log
	if err := db.recover(); err != nil {
		db.log = old
		return db.fail(err)
	}
	db.pool = buffer.New(db.file, db.opts.CachePages)
	db.snaps.current.Store(db.log.Position().LastTx)
	if c.Reset != nil {
		c.Reset()
	}
	if err := errors.Join(old.Close(), db.refreshCatalogCache(db.LastTx())); err != nil {
		return db.fail(err)
	}
	return lost
}

// create receives the first batch, which is everything. The data file gets its name last, so
// a copy that has one is complete.
func (c *Copy) create(pages func(func(page.Page, error) bool), size int, b *Batch) error {
	db := c.db
	path := filepath.Join(db.dir, dataName)
	f, err := db.fs.Create(path + ".tmp")
	if err != nil {
		return err
	}
	file := storage.New(f, size)
	fail := func(err error) error { return errors.Join(err, f.Close()) }
	lsn, want := uint64(0), uint64(0)
	next := page.ID(0)
	for p, err := range pages {
		if err == nil && p.ID() != next {
			err = fmt.Errorf("%w: got page %d, not %d", ErrCorrupt, p.ID(), next)
		}
		if err == nil {
			err = file.Write(p)
		}
		if err != nil {
			return fail(err)
		}
		if next == 0 {
			want = le.Uint64(p[metaPages:])
		}
		next++
		lsn = max(lsn, p.LSN())
	}
	if next == 0 || uint64(next) != want {
		return fail(fmt.Errorf("%w: got %d pages, not %d", ErrCorrupt, next, want))
	}
	if err := file.Sync(); err != nil {
		return fail(err)
	}
	log, err := wal.Create(db.fs, filepath.Join(db.dir, walName), size, wal.Position{Seq: 1, LSN: lsn + 1, LastTx: b.Tx})
	if err != nil {
		return fail(err)
	}
	if err = db.fs.Rename(path+".tmp", path); err == nil {
		err = db.fs.SyncDir(db.dir)
	}
	if err != nil {
		return errors.Join(fail(err), log.Close())
	}
	db.file, db.log = file, log
	db.ready()
	return db.refreshCatalogCache(db.LastTx())
}
