package engine

import (
	"time"

	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sahil0017/aurex/core/index/btree"
	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/wal"
)

// Tx is a transaction. It sees a consistent state plus its own changes, and must
// be used by one goroutine at a time.
//
// A write transaction edits private copies of pages, which are published only
// after they are durable in the log. Rolling back just discards them.
type Tx struct {
	db        *DB
	space     string
	writable  bool
	done      bool
	committed bool
	broken    error // set when a change was left half made
	snapTx    uint64
	shadows   map[page.ID]*shadow
	near      []page.ID // of the shadows in memory
	spill     *spill    // where the others are, or nil
	version   uint64
	catVer    uint64 // bumped on CreateCollection / DropCollection

	// Memo is for callers to keep what they have worked out from this transaction,
	// so that later statements in it need not do so again.
	Memo map[string]any
	// Allow, if set, is asked before a query reads a collection of records, by its name.
	Allow func(collection string) error
	// Timed asks callers to time their steps, for EXPLAIN ANALYZE.
	Timed bool
	// Stop, once closed, makes reading fail with ErrStopped. Clear it before committing.
	Stop <-chan struct{}
	// Wasted is told of reads that passed over many records to keep a few, and of the
	// index that would save it.
	Wasted func(index string, read, kept int)
	// Nested is how many triggers have led to what is being done.
	Nested int
	// Now is the time for what the transaction writes, or zero for the present.
	Now time.Time

	// Numbers is for callers to say where the numbers they give things come from.
	Numbers any
	// Ended, if set, is called when the transaction ends, with whether it was committed.
	Ended func(committed bool)
	ended []func(committed bool)

	sketch bool
	grown  int                    // pages taken into use, less those given up
	later  map[string]*later      // writes waiting, by collection
	open   map[string]*Collection // returned before; each notices changes to the catalog
}

// ErrStopped means that Tx.Stop was closed.
var ErrStopped = errors.New("stopped by request")

// Stopped reports whether Stop was closed, for work that goes long without reading.
func (tx *Tx) Stopped() bool {
	select {
	case <-tx.Stop: // a nil channel is never ready
		return true
	default:
		return false
	}
}

// Begin starts a transaction, which must be ended with Commit or Rollback.
// Read transactions run against a non-blocking MVCC page snapshot and never
// delay commits. Prefer View, Update, or Batch.
func (db *DB) Begin(writable bool) (*Tx, error) {
	if writable {
		db.writer.Lock()
		if err := db.usable(); err != nil {
			db.writer.Unlock()
			return nil, err
		}
		if db.follows {
			db.writer.Unlock()
			return nil, ErrFollows
		}
		return &Tx{db: db, space: db.space, writable: true, snapTx: ^uint64(0), shadows: make(map[page.ID]*shadow, 8)}, nil
	}
	tx := &Tx{db: db, space: db.space, writable: false}
	snap, err := db.snaps.acquire(tx, &db.failed)
	if err != nil {
		return nil, err
	}
	tx.snapTx = snap
	return tx, nil
}

// Sketch starts a write transaction that can never be committed. It starts from the state
// a read transaction would see, others neither see it nor wait for it, and it does not
// wait for them.
func (db *DB) Sketch() (*Tx, error) {
	if db.follows {
		return nil, ErrFollows
	}
	tx, err := db.Begin(false)
	if err == nil {
		tx.writable, tx.sketch, tx.shadows = true, true, map[page.ID]*shadow{}
	}
	return tx, err
}

// latest reports whether the transaction sees all that is committed, now and until it
// ends.
func (tx *Tx) latest() bool { return tx.writable && !tx.sketch }

// View runs fn in a read transaction.
func (db *DB) View(fn func(*Tx) error) error {
	tx, err := db.Begin(false)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}

// Update runs fn in a write transaction, committing if it returns nil.
func (db *DB) Update(fn func(*Tx) error) error {
	tx, err := db.Begin(true)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (tx *Tx) end() {
	tx.done = true
	tx.endSpill()
	tx.shadows, tx.near, tx.later = nil, nil, nil
	if tx.Ended != nil {
		tx.Ended(tx.committed)
	}
	for _, fn := range tx.ended {
		fn(tx.committed)
	}
	if tx.latest() {
		tx.db.writer.Unlock()
	} else {
		pool := tx.db.pool // a copy may get another as soon as nobody reads
		if tx.db.snaps.release(tx) && pool.HasVersions() {
			oldest, _ := tx.db.snaps.globalOldest()
			if err := pool.Prune(oldest); err != nil {
				tx.db.fail(err)
			}
		}
	}
}

// OnEnd adds something to call when the transaction ends, after Ended. For a write
// transaction, that is before the next one begins.
func (tx *Tx) OnEnd(fn func(committed bool)) { tx.ended = append(tx.ended, fn) }

// Rollback discards the transaction. It does nothing if it has already ended.
func (tx *Tx) Rollback() {
	if !tx.done {
		tx.end()
	}
}

// Commit makes the transaction durable and then visible. If it returns ErrFailed
// the transaction may or may not have been saved; reopening settles which. See
// RequireCopies for ErrFewCopies and ErrUnconfirmed.
func (tx *Tx) Commit() error {
	saved, err := tx.commit()
	if err != nil || saved == 0 {
		return err
	}
	// Others can write meanwhile, and be confirmed together with this.
	return tx.db.feeds.wait(saved, tx.db.snaps.closed.Load)
}

// commit returns the number of the transaction, or 0 if it changed nothing.
func (tx *Tx) commit() (uint64, error) {
	if tx.done {
		return 0, ErrTxDone
	}
	defer tx.end()
	if !tx.latest() {
		return 0, ErrReadOnly
	}
	if tx.broken != nil {
		return 0, fmt.Errorf("cannot commit after an earlier error: %w", tx.broken)
	}
	if err := tx.settle(); err != nil {
		return 0, err
	}
	db := tx.db
	ids := slices.Sorted(maps.Keys(tx.shadows))
	if len(ids) > 0 {
		if err := db.feeds.enough(); err != nil {
			return 0, err
		}
		if db.opts.Term > 0 {
			meta, err := pager{tx}.Mut(0)
			if err != nil {
				return 0, err
			}
			le.PutUint64(meta[metaTerm:], db.opts.Term)
			le.PutUint64(meta[metaIndex:], le.Uint64(meta[metaIndex:])+1)
			ids = slices.Sorted(maps.Keys(tx.shadows))
		}
	}
	lsn := db.log.Position().LSN
	changed := ids[:0]
	wrote, err := db.log.Commit(func(yield func(wal.Change, error) bool) {
		for _, id := range ids {
			c, err := tx.change(id, true)
			if err == nil && c.Base != nil && bytes.Equal(c.Base, c.New) {
				continue
			}
			if err != nil {
				yield(c, err)
				return
			}
			changed = append(changed, id)
			c.New.SetLSN(lsn)
			c.New.Seal()
			if !yield(c, nil) {
				return
			}
		}
	})
	if err != nil && len(changed) == 0 {
		return 0, err // nothing has been written
	}
	if err != nil {
		return 0, db.fail(err)
	}
	tx.committed = true
	if !wrote {
		return 0, nil
	}
	newTx := db.log.Position().LastTx
	db.feeds.tell(changed, newTx)

	// The transaction is durable, so later trouble stops the database but does
	// not make this commit fail. Install all changed pages before advancing the
	// published snapshot watermark so concurrent readers always see atomic
	// transactions without ever blocking commits.
	//
	// Until then the old pages must be kept too, for readers who start meanwhile. After a
	// large transaction they may not fit in memory, so if there are no readers, new ones
	// wait instead.
	alone := tx.spill != nil && db.snaps.hold()
	oldest := newTx
	if !alone {
		oldest = db.snaps.oldestForInstall(newTx)
	}
	for _, id := range changed {
		c, err := tx.change(id, !alone)
		if err == nil {
			c.New.SetLSN(lsn)
			c.New.Seal()
			err = db.pool.InstallAt(c.Base, c.New, newTx, oldest)
		}
		if err != nil {
			db.fail(err)
			break
		}
	}
	if db.failed.Load() == nil {
		if tx.catVer > 0 {
			_ = db.refreshCatalogCache(newTx)
		} else if cs := db.catCache.Load(); cs != nil {
			// Catalog didn't change; advance its valid txID so current readers keep hitting it.
			db.catCache.Store(&catalogSnapshot{txID: newTx, roots: cs.roots, shared: cs.shared})
		}
		if alone {
			db.snaps.current.Store(newTx)
		} else if pubOldest, hasOlder := db.snaps.publish(newTx); !hasOlder {
			if err := db.pool.PrunePages(changed, pubOldest); err != nil {
				db.fail(err)
			}
		}
	}
	if alone {
		db.snaps.letGo()
	}
	db.feeds.wake()
	if db.failed.Load() == nil && db.log.Size() >= db.opts.CheckpointBytes {
		db.checkpoint() // records its own failure
	}
	return newTx, nil
}

// change returns a page after the transaction, and before it if that is wanted.
func (tx *Tx) change(id page.ID, before bool) (c wal.Change, err error) {
	s := tx.shadows[id]
	if before {
		if c.Base, err = tx.original(id, s); err != nil {
			return c, err
		}
	}
	if c.New = s.p; s.p == nil {
		c.New, err = tx.bringBack(s)
	}
	return c, err
}

// pager implements btree.Pager without adding its methods to Tx's public API.
type pager struct{ tx *Tx }

func (g pager) PageSize() int   { return g.tx.db.file.PageSize() }
func (g pager) Version() uint64 { return g.tx.version }

func (g pager) Page(id page.ID) (page.Page, error) {
	// Everything that can take long reads pages, so this is soon noticed.
	if g.tx.Stop != nil {
		select {
		case <-g.tx.Stop:
			return nil, ErrStopped
		default:
		}
	}
	if g.tx.shadows != nil {
		if s, ok := g.tx.shadows[id]; ok {
			return g.tx.fetch(id, s, false)
		}
	}
	return g.tx.db.pool.GetAt(id, g.tx.snapTx)
}

func (g pager) Mut(id page.ID) (page.Page, error) {
	g.tx.version++
	if s, ok := g.tx.shadows[id]; ok {
		return g.tx.fetch(id, s, true)
	}
	base, err := g.tx.db.pool.GetAt(id, g.tx.snapTx)
	if err != nil {
		return nil, err
	}
	s := &shadow{p: base.Clone()}
	if len(g.tx.near) < g.tx.db.opts.TxPages/4 {
		s.base = base // the rest are looked up again on commit, to have room for more changes
	}
	g.tx.keep(id, s)
	return s.p, nil
}

func (g pager) Alloc(t page.Type) (page.Page, error) {
	g.tx.grown++
	meta, err := g.Mut(0)
	if err != nil {
		return nil, err
	}
	if id := page.ID(le.Uint64(meta[metaFree:])); id != 0 {
		p, err := g.Mut(id)
		if err != nil {
			return nil, err
		}
		if p.Type() != page.Free {
			return nil, fmt.Errorf("%w: page %d is on the free list but in use", ErrCorrupt, id)
		}
		le.PutUint64(meta[metaFree:], uint64(p.Link()))
		p.Reset(id, t)
		return p, nil
	}
	n := le.Uint64(meta[metaPages:])
	le.PutUint64(meta[metaPages:], n+1)
	p := page.New(g.PageSize(), page.ID(n), t)
	g.tx.keep(page.ID(n), &shadow{p: p, added: true})
	return p, nil
}

func (g pager) Free(id page.ID) error {
	g.tx.grown--
	meta, err := g.Mut(0)
	if err != nil {
		return err
	}
	p, err := g.Mut(id)
	if err != nil {
		return err
	}
	p.Reset(id, page.Free)
	p.SetLink(page.ID(le.Uint64(meta[metaFree:])))
	le.PutUint64(meta[metaFree:], uint64(id))
	return nil
}

func (tx *Tx) check(write bool) error {
	switch {
	case tx.done:
		return ErrTxDone
	case write && !tx.writable:
		return ErrReadOnly
	}
	return tx.broken
}

// spoil prevents committing after a change that failed part way.
func (tx *Tx) spoil(err error) error {
	if err != nil {
		tx.broken = err
	}
	return err
}

func (tx *Tx) catalog() (*btree.Tree, error) {
	meta, err := pager{tx}.Page(0)
	if err != nil {
		return nil, err
	}
	return btree.Open(pager{tx}, page.ID(le.Uint64(meta[metaCatalog:]))), nil
}

// Catalog entries are {u8 version = 1, u64 root}.
func decodeEntry(name string, v []byte) (page.ID, error) {
	if len(v) != 9 || v[0] != 1 {
		return 0, fmt.Errorf("%w: catalog entry for %q", ErrCorrupt, name)
	}
	return page.ID(le.Uint64(v[1:])), nil
}

// Collection is a set of records ordered by key.
type Collection struct {
	tx     *Tx
	name   string
	root   page.ID
	catVer uint64
	cached bool
	open   btree.Tree // on root, if cached
}

// tree returns the collection's B+ tree, caching its root page ID for the
// duration of the transaction and invalidating automatically if any collection
// is created or dropped.
func (c *Collection) tree() (*btree.Tree, error) {
	t, err := c.find()
	if err != nil || len(c.tx.later) == 0 {
		return t, err
	}
	if l := c.tx.later[c.name]; l != nil {
		delete(c.tx.later, c.name)
		if err := l.write(t); err != nil {
			return nil, c.tx.spoil(err)
		}
	}
	return t, nil
}

func (c *Collection) find() (*btree.Tree, error) {
	if c.cached && c.catVer == c.tx.catVer {
		return &c.open, nil
	}
	cat, err := c.tx.catalog()
	if err != nil {
		return nil, err
	}
	v, ok, err := cat.Get([]byte(c.name))
	if err != nil {
		return nil, err
	}
	if !ok {
		c.cached = false
		return nil, fmt.Errorf("%w: %q", ErrNoCollection, c.name)
	}
	root, err := decodeEntry(c.name, v)
	if err != nil {
		return nil, err
	}
	c.root = root
	c.catVer = c.tx.catVer
	c.cached = true
	c.open = btree.Make(pager{c.tx}, root)
	return &c.open, nil
}

func (db *DB) refreshCatalogCache(txID uint64) error {
	meta, err := db.pool.Get(0)
	if err != nil {
		return err
	}
	cat := btree.Open(poolPager{db: db}, page.ID(le.Uint64(meta[metaCatalog:])))
	roots := make(map[string]page.ID)
	cur := cat.Seek(nil)
	for ; cur.Valid(); cur.Next() {
		v, err := cur.Value()
		if err != nil {
			return err
		}
		name := string(cur.Key())
		root, err := decodeEntry(name, v)
		if err != nil {
			return err
		}
		roots[name] = root
	}
	if err := cur.Err(); err != nil {
		return err
	}
	db.catCache.Store(&catalogSnapshot{txID: txID, roots: roots, shared: new(sync.Map)})
	return nil
}

type poolPager struct{ db *DB }

func (g poolPager) PageSize() int                      { return g.db.file.PageSize() }
func (g poolPager) Page(id page.ID) (page.Page, error) { return g.db.pool.Get(id) }
func (g poolPager) Mut(page.ID) (page.Page, error)     { return nil, ErrReadOnly }
func (g poolPager) Alloc(page.Type) (page.Page, error) { return nil, ErrReadOnly }
func (g poolPager) Free(page.ID) error                 { return ErrReadOnly }
func (g poolPager) Version() uint64                    { return 0 }
func (g poolPager) Rest() error                        { return nil }

// Shared holds what callers have worked out from the set of collections, for every
// transaction that sees the same set. It is nil if this transaction has changed the
// set, or reads an earlier state.
func (tx *Tx) Shared() *sync.Map {
	if tx.catVer == 0 {
		if cs := tx.db.catCache.Load(); cs != nil && (tx.latest() || tx.snapTx == cs.txID) {
			if tx.space == "" {
				return cs.shared
			}
			m, _ := cs.spaces.LoadOrStore(tx.space, new(sync.Map))
			return m.(*sync.Map)
		}
	}
	return nil
}

// ForgetShared makes later transactions start with an empty Shared, for a change to
// what callers keep there that creates and drops no collection.
func (tx *Tx) ForgetShared() { tx.catVer++ }

func (tx *Tx) Collection(name string) (*Collection, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	if c := tx.open[name]; c != nil && c.catVer == tx.catVer {
		return c, nil
	}
	c, err := tx.collection(tx.space + name)
	if err != nil {
		return nil, err
	}
	if tx.open == nil {
		tx.open = map[string]*Collection{}
	}
	tx.open[name] = c
	return c, nil
}

func (tx *Tx) collection(name string) (*Collection, error) {
	// Fast path: when reading at the latest catalog snapshot (or writing before
	// any DDL in this tx), resolve the root page ID directly from the immutable
	// atomic catalog cache without descending the catalog B+ tree.
	if tx.catVer == 0 {
		if cs := tx.db.catCache.Load(); cs != nil && (tx.latest() || tx.snapTx == cs.txID) {
			root, ok := cs.roots[name]
			if !ok {
				return nil, fmt.Errorf("%w: %q", ErrNoCollection, name)
			}
			return &Collection{tx: tx, name: name, root: root, catVer: 0, cached: true, open: btree.Make(pager{tx}, root)}, nil
		}
	}
	c := &Collection{tx: tx, name: name}
	if _, err := c.tree(); err != nil {
		return nil, err
	}
	return c, nil
}

func (tx *Tx) CreateCollection(name string) (*Collection, error) {
	if err := tx.check(true); err != nil {
		return nil, err
	}
	name = tx.space + name
	cat, err := tx.catalog()
	if err != nil {
		return nil, err
	}
	if err := cat.Validate([]byte(name), nil); err != nil {
		return nil, fmt.Errorf("collection name: %w", err)
	}
	if _, ok, err := cat.Get([]byte(name)); err != nil {
		return nil, err
	} else if ok {
		return nil, fmt.Errorf("%w: %q", ErrCollectionExists, name)
	}
	t, err := btree.Create(pager{tx})
	if err != nil {
		return nil, tx.spoil(err)
	}
	if err := cat.Put([]byte(name), le.AppendUint64([]byte{1}, uint64(t.Root()))); err != nil {
		return nil, tx.spoil(err)
	}
	tx.catVer++
	return &Collection{tx: tx, name: name, root: t.Root(), catVer: tx.catVer, cached: true, open: *t}, nil
}

// DropCollection deletes a collection and frees its pages for reuse.
func (tx *Tx) DropCollection(name string) error {
	if err := tx.check(true); err != nil {
		return err
	}
	name = tx.space + name
	t, err := (&Collection{tx: tx, name: name}).tree()
	if err != nil {
		return err
	}
	cat, err := tx.catalog()
	if err != nil {
		return err
	}
	if err := t.Drop(); err != nil {
		return tx.spoil(err)
	}
	_, err = cat.Delete([]byte(name))
	if err == nil {
		tx.catVer++
	}
	return tx.spoil(err)
}

// Collections returns the names of all collections in order, in the space it reads.
func (tx *Tx) Collections() ([]string, error) {
	all, err := tx.collections(tx.space)
	if tx.space != "" {
		for i, n := range all {
			all[i] = n[len(tx.space):]
		}
		return all, err
	}
	return slices.DeleteFunc(all, func(n string) bool { return strings.HasPrefix(n, spacePrefix) }), err
}

// collections returns full names, of every space if the prefix is empty.
func (tx *Tx) collections(prefix string) ([]string, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	cat, err := tx.catalog()
	if err != nil {
		return nil, err
	}
	var out []string
	c := cat.Seek([]byte(prefix))
	for ; c.Valid() && bytes.HasPrefix(c.Key(), []byte(prefix)); c.Next() {
		out = append(out, string(c.Key()))
	}
	return out, c.Err()
}

// Get returns a record's value, or ErrNotFound.
func (c *Collection) Get(key []byte) ([]byte, error) {
	if err := c.tx.check(false); err != nil {
		return nil, err
	}
	t, err := c.tree()
	if err != nil {
		return nil, err
	}
	v, ok, err := t.Get(key)
	if err == nil && !ok {
		err = ErrNotFound
	}
	return v, err
}

// Look is Get without copying. The value must not be modified, and is valid only
// until the transaction ends or next changes the collection.
func (c *Collection) Look(key []byte) ([]byte, error) {
	if err := c.tx.check(false); err != nil {
		return nil, err
	}
	t, err := c.tree()
	if err != nil {
		return nil, err
	}
	v, ok, err := t.Look(key)
	if err == nil && !ok {
		err = ErrNotFound
	}
	return v, err
}

func (c *Collection) write(key, val []byte, allowed func(exists bool) error) error {
	if err := c.tx.check(true); err != nil {
		return err
	}
	t, err := c.tree()
	if err != nil {
		return err
	}
	if err := t.Validate(key, val); err != nil {
		return err
	}
	err = t.PutIf(key, val, allowed)
	if r, ok := err.(*btree.Refused); ok {
		return r.Err
	}
	return c.tx.spoil(err)
}

// Put stores a record, replacing any existing one.
func (c *Collection) Put(key, val []byte) error { return c.write(key, val, nil) }

// Insert stores a new record, or returns ErrExists.
func (c *Collection) Insert(key, val []byte) error {
	return c.write(key, val, func(exists bool) error {
		if exists {
			return ErrExists
		}
		return nil
	})
}

// Update replaces an existing record, or returns ErrNotFound.
func (c *Collection) Update(key, val []byte) error {
	return c.write(key, val, func(exists bool) error {
		if !exists {
			return ErrNotFound
		}
		return nil
	})
}

// Delete removes a record, or returns ErrNotFound.
func (c *Collection) Delete(key []byte) error {
	if err := c.tx.check(true); err != nil {
		return err
	}
	t, err := c.tree()
	if err != nil {
		return err
	}
	ok, err := t.Delete(key)
	if err != nil {
		return c.tx.spoil(err)
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// ErrStop ends a Scan early without an error.
var ErrStop = errors.New("stop")

// Scan calls fn in key order for records with start <= key < end. A nil bound is
// open. fn may keep its arguments and may modify the collection.
func (c *Collection) Scan(start, end []byte, fn func(key, val []byte) error) error {
	if err := c.tx.check(false); err != nil {
		return err
	}
	t, err := c.tree()
	if err != nil {
		return err
	}
	version := c.tx.version
	cur := t.Seek(start)
	for ; cur.Valid(); cur.Next() {
		if end != nil && bytes.Compare(cur.Key(), end) >= 0 {
			break
		}
		v, err := cur.Value()
		if err != nil {
			return err
		}
		if err := fn(cur.Key(), v); errors.Is(err, ErrStop) {
			return nil
		} else if err != nil {
			return err
		}
		if c.tx.version != version { // fn may have dropped the collection
			version = c.tx.version
			if _, err := c.tree(); err != nil {
				return err
			}
		}
	}
	return cur.Err()
}

// Each is Scan without copying. Keys and values must not be modified, and are valid
// only until the transaction ends or next changes the collection. fn must not change
// the collection.
func (c *Collection) Each(start, end []byte, fn func(key, val []byte) error) error {
	if err := c.tx.check(false); err != nil {
		return err
	}
	t, err := c.tree()
	if err != nil {
		return err
	}
	if err := t.ScanRange(start, end, fn); !errors.Is(err, ErrStop) {
		return err
	}
	return nil
}

// Estimate returns about how many records have start <= key < end, by reading a few
// pages. A nil bound is open.
func (c *Collection) Estimate(start, end []byte) (int, error) {
	if err := c.tx.check(false); err != nil {
		return 0, err
	}
	t, err := c.tree()
	if err != nil {
		return 0, err
	}
	return t.Estimate(start, end)
}

// Report summarises a successful Check.
type Report struct {
	Collections, Records int
	Pages, FreePages     uint64
}

// Check verifies every tree, and that each page is either used exactly once or
// on the free list.
func (tx *Tx) Check() (Report, error) {
	var r Report
	if err := tx.check(false); err != nil {
		return r, err
	}
	if err := tx.settle(); err != nil {
		return r, err
	}
	meta, err := pager{tx}.Page(0)
	if err != nil {
		return r, err
	}
	r.Pages = le.Uint64(meta[metaPages:])
	seen := map[page.ID]bool{0: true}
	visit := func(id page.ID) error {
		if uint64(id) >= r.Pages {
			return fmt.Errorf("%w: reference to unallocated page %d", ErrCorrupt, id)
		}
		if seen[id] {
			return fmt.Errorf("%w: page %d is used twice", ErrCorrupt, id)
		}
		seen[id] = true
		return nil
	}
	cat, err := tx.catalog()
	if err != nil {
		return r, err
	}
	if _, err := cat.Check(visit); err != nil {
		return r, fmt.Errorf("catalog: %w", err)
	}
	names, err := tx.collections("")
	if err != nil {
		return r, err
	}
	for _, name := range names {
		t, err := (&Collection{tx: tx, name: name}).tree()
		if err != nil {
			return r, err
		}
		n, err := t.Check(visit)
		if err != nil {
			return r, fmt.Errorf("collection %q: %w", name, err)
		}
		r.Collections++
		r.Records += n
	}
	for id := page.ID(le.Uint64(meta[metaFree:])); id != 0; r.FreePages++ {
		if err := visit(id); err != nil {
			return r, fmt.Errorf("free list: %w", err)
		}
		p, err := pager{tx}.Page(id)
		if err != nil {
			return r, err
		}
		if p.Type() != page.Free {
			return r, fmt.Errorf("%w: page %d is on the free list but in use", ErrCorrupt, id)
		}
		id = p.Link()
	}
	if uint64(len(seen)) != r.Pages {
		return r, fmt.Errorf("%w: %d pages are neither used nor free", ErrCorrupt, r.Pages-uint64(len(seen)))
	}
	return r, nil
}
