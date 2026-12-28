// Package engine ties pages, log, cache and trees into an embedded, durable,
// transactional store of named collections of key-value records.
package engine

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sahil0017/aurex/core/buffer"
	"github.com/sahil0017/aurex/core/index/btree"
	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/storage"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/core/wal"
)

var (
	ErrClosed           = errors.New("database is closed")
	ErrFailed           = errors.New("database stopped after an I/O failure; reopen it to recover")
	ErrTxDone           = errors.New("transaction has already ended")
	ErrReadOnly         = errors.New("transaction is read-only")
	ErrNotFound         = errors.New("record not found")
	ErrExists           = errors.New("record already exists")
	ErrNoCollection     = errors.New("collection not found")
	ErrCollectionExists = errors.New("collection already exists")
	ErrCorrupt          = page.ErrCorrupt
	ErrKeySize          = btree.ErrKeySize
	ErrValueSize        = btree.ErrValueSize
)

const (
	dataName  = "data.aurex"
	walName   = "wal"
	lockName  = "LOCK"
	metaMagic = "AUREXDB\x00"
	// Since format 2, entries of record indexes do not repeat the primary key. Since 3,
	// relations are not JSON, and claims have no list of where they were made. Format 4 was for
	// databases with permissions, tenants or triggers, which an earlier AUREX would ignore.
	// Since 5, the keys of claims hold numbers, not text. Earlier
	// formats are still read, and become the present one when opened, so that an earlier
	// AUREX, which would misread it, refuses the database.
	metaFormat = 5

	// Meta page fields.
	metaVersion  = page.HeaderSize + 8
	metaPageSize = page.HeaderSize + 12
	metaPages    = page.HeaderSize + 16 // pages allocated so far, including this one
	metaFree     = page.HeaderSize + 24 // head of the free list
	metaCatalog  = page.HeaderSize + 32 // root of the catalog tree
	metaEnd      = page.HeaderSize + 40
	metaTerm     = page.HeaderSize + 40 // these two are the Position; 0 outside a cluster
	metaIndex    = page.HeaderSize + 48
)

var le = binary.LittleEndian

type Options struct {
	// PageSize is fixed when the database is created: a power of two from 4096
	// to 32768. Zero means 8192, or whatever an existing database uses.
	PageSize int
	// CachePages is the number of pages kept in memory. Zero means 4096.
	CachePages int
	// CheckpointBytes is the log size that triggers a checkpoint. Zero means 64 MiB.
	CheckpointBytes int64
	// TxPages is how many changed pages a transaction keeps in memory. The rest wait in a
	// file in the database's directory until it ends. Zero means 16384.
	TxPages int
	// FS is the filesystem. Nil means the operating system's.
	FS vfs.FS
	// Key encrypts everything stored. It is chosen when the database is created, has
	// vfs.KeySize bytes, and is needed each time. Without it the data is lost.
	Key []byte
	// Cluster allows opening a folder that belongs to a cluster, which only what runs the
	// cluster may do.
	Cluster bool
	// Term is given to the leader of a cluster, and marks everything it commits.
	Term uint64
}

// Position says how far a database in a cluster is. Each term has one leader, which counts its
// commits. So two databases with the same position are the same, and of two positions the
// greater has everything that a majority has confirmed for the smaller.
type Position struct{ Term, Index uint64 }

// Less compares positions.
func (p Position) Less(q Position) bool {
	return p.Term < q.Term || p.Term == q.Term && p.Index < q.Index
}

func positionOf(meta page.Page) Position {
	return Position{le.Uint64(meta[metaTerm:]), le.Uint64(meta[metaIndex:])}
}

// Position is that of the last commit.
func (db *DB) Position() (Position, error) {
	meta, err := db.pool.Get(0)
	if err != nil {
		return Position{}, err
	}
	return positionOf(meta), nil
}

// DB is safe for concurrent use. One write transaction runs at a time. Any
// number of read transactions run alongside it, but a commit waits for active
// readers to finish before publishing its changes.
type DB struct {
	*store
	space string // put before the name of every collection; see Space
}

// store is what all spaces of a database share.
type store struct {
	base vfs.FS // as given
	fs   vfs.FS // and encrypted, if there is a key
	dir  string
	opts Options
	lock io.Closer
	file *storage.File
	pool *buffer.Pool
	log  *wal.Log

	writer   sync.Mutex // held by the write transaction, and by checkpoints
	snaps    *snapshotTracker
	batcher  *batcher
	catCache atomic.Pointer[catalogSnapshot]
	failed   atomic.Pointer[error]
	spills   atomic.Uint64 // files made for large transactions
	feeds    feeds         // to copies that follow this database
	follows  bool          // this is such a copy
}

type catalogSnapshot struct {
	txID  uint64
	roots map[string]page.ID
	// shared belongs to callers. It lasts until a collection is created or dropped.
	shared *sync.Map
	spaces sync.Map // the same for each space other than the first: name -> *sync.Map
}

// Open opens the database in dir, creating it if needed and recovering from any
// crash.
func Open(dir string, opts Options) (*DB, error) {
	if opts.FS == nil {
		opts.FS = vfs.OS{}
	}
	if opts.CachePages <= 0 {
		opts.CachePages = 4096
	}
	if opts.TxPages <= 0 {
		opts.TxPages = 16384
	}
	if opts.CheckpointBytes <= 0 {
		opts.CheckpointBytes = 64 << 20
	}
	if opts.PageSize != 0 && !page.ValidSize(opts.PageSize) {
		return nil, fmt.Errorf("page size %d is not a power of two from %d to %d", opts.PageSize, page.MinSize, page.MaxSize)
	}
	files, err := withKey(opts.FS, opts.Key)
	if err != nil {
		return nil, err
	}
	db := &DB{store: &store{base: opts.FS, fs: files, dir: dir, opts: opts}}
	if err := db.fs.MkdirAll(filepath.Join(dir, walName)); err != nil {
		return nil, err
	}
	// Said here too, as whatever follows into a copy holds its lock.
	if names, err := db.fs.List(dir); err == nil {
		if err := db.belongs(names); err != nil {
			return nil, fmt.Errorf("open %s: %w", dir, err)
		}
	}
	if db.lock, err = db.fs.Lock(filepath.Join(dir, lockName)); err != nil {
		return nil, err
	}
	if err := db.open(); err != nil {
		if db.file != nil {
			db.file.Close()
		}
		db.lock.Close()
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	return db, nil
}

func (db *DB) open() error {
	names, err := db.fs.List(db.dir)
	if err != nil {
		return err
	}
	if err := db.belongs(names); err != nil {
		return err
	}
	if err := removeCompact(db.base, db.dir); err != nil {
		return err
	}
	if err := removeSpills(db.fs, db.dir, names); err != nil {
		return err
	}
	exists := false
	for _, n := range names {
		exists = exists || n == dataName
	}
	if !exists {
		if err := db.create(); err != nil {
			return err
		}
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
	if db.opts.PageSize != 0 && db.opts.PageSize != size {
		return fmt.Errorf("database uses page size %d, not %d", size, db.opts.PageSize)
	}
	if err := db.recover(); err != nil {
		return err
	}
	db.ready()
	if _, err := db.pool.Get(0); err != nil {
		db.log.Close()
		return err
	}
	if err := db.upgrade(); err != nil {
		db.log.Close()
		return err
	}
	// Best-effort warm of the atomic catalog cache; if the catalog page is
	// corrupt, leave catCache nil so tx.Check() / Collection() reports it.
	_ = db.refreshCatalogCache(db.log.Position().LastTx)
	return nil
}

// belongs returns an error if the folder is for something else to change.
func (db *DB) belongs(names []string) error {
	if slices.Contains(names, ClusterName) != db.opts.Cluster {
		if db.opts.Cluster {
			return errors.New("the folder does not belong to a cluster")
		}
		return ErrCluster
	}
	if slices.Contains(names, copyName) {
		return ErrCopy
	}
	return nil
}

// ready makes what transactions need, once there are a data file and a log.
func (db *DB) ready() {
	db.pool = buffer.New(db.file, db.opts.CachePages)
	db.snaps = newSnapshotTracker(db.log.Position().LastTx)
	db.batcher = newBatcher(db)
}

// upgrade marks a database written by an earlier version as having the present format.
func (db *DB) upgrade() error {
	meta, err := db.pool.Get(0)
	if err != nil || le.Uint32(meta[metaVersion:]) >= metaFormat {
		return err
	}
	return db.require(metaFormat)
}

// Format is the version of the data format.
func (db *DB) Format() (int, error) {
	meta, err := db.pool.Get(0)
	if err != nil {
		return 0, err
	}
	return int(le.Uint32(meta[metaVersion:])), nil
}

// require makes the format at least the one given, so that versions of AUREX that do not
// know it refuse the database.
func (db *DB) require(format int) error {
	if now, err := db.Format(); err != nil || now >= format {
		return err
	}
	err := db.Update(func(tx *Tx) error {
		meta, err := pager{tx}.Mut(0)
		if err == nil {
			le.PutUint32(meta[metaVersion:], uint32(format))
		}
		return err
	})
	if err != nil {
		return err
	}
	return db.Checkpoint() // since only the data file is looked at to find the format
}

// create writes an empty database. The data file appears last and atomically.
func (db *DB) create() error {
	walDir := filepath.Join(db.dir, walName)
	size := db.opts.PageSize
	if size == 0 {
		size = 8192
	}
	// A log without data means the data file was lost, unless creation was
	// interrupted, in which case the log is still empty.
	if end, n, found, err := wal.Replay(db.fs, walDir, size, nil); err != nil {
		return fmt.Errorf("data file is missing and the log is unusable: %w", err)
	} else if found && (n > 0 || end != wal.Position{Seq: 1}) {
		return fmt.Errorf("%w: data file is missing but the log is not empty", ErrCorrupt)
	}
	log, err := wal.Create(db.fs, walDir, size, wal.Position{Seq: 1})
	if err != nil {
		return err
	}
	if err := log.Close(); err != nil {
		return err
	}

	catalog := page.New(size, 1, page.Leaf)
	catalog.Seal()
	meta := page.New(size, 0, page.Meta)
	copy(meta.Body(), metaMagic)
	le.PutUint32(meta[metaVersion:], metaFormat)
	le.PutUint32(meta[metaPageSize:], uint32(size))
	le.PutUint64(meta[metaPages:], 2)
	le.PutUint64(meta[metaCatalog:], 1)
	meta.Seal()

	path := filepath.Join(db.dir, dataName)
	f, err := db.fs.Create(path + ".tmp")
	if err != nil {
		return err
	}
	defer f.Close()
	s := storage.New(f, size)
	for _, p := range []page.Page{meta, catalog} {
		if err := s.Write(p); err != nil {
			return err
		}
	}
	if err := s.Sync(); err != nil {
		return err
	}
	if err := db.fs.Rename(path+".tmp", path); err != nil {
		return err
	}
	return db.fs.SyncDir(db.dir)
}

// readPageSize reads the fixed fields of the meta page. They never change and
// lie within the first sector, so they are readable even if the page is torn.
func readPageSize(f vfs.File) (int, error) {
	b := make([]byte, metaEnd)
	if _, err := f.ReadAt(b, 0); err != nil {
		return 0, fmt.Errorf("%w: cannot read the data file header: %v", ErrCorrupt, err)
	}
	if vfs.IsEncrypted(b) {
		return 0, vfs.ErrNoKey
	}
	if string(b[page.HeaderSize:][:8]) != metaMagic {
		return 0, fmt.Errorf("%w: not an AUREX data file", ErrCorrupt)
	}
	if v := le.Uint32(b[metaVersion:]); v < 1 || v > metaFormat {
		return 0, fmt.Errorf("unsupported data format version %d", v)
	}
	size := int(le.Uint32(b[metaPageSize:]))
	if !page.ValidSize(size) {
		return 0, fmt.Errorf("%w: page size %d", ErrCorrupt, size)
	}
	return size, nil
}

// recover brings the data file up to date with the log, then starts a new log.
// It can be interrupted and repeated at any point.
func (db *DB) recover() error {
	walDir := filepath.Join(db.dir, walName)
	pos, n, found, err := wal.Replay(db.fs, walDir, db.file.PageSize(), db.file.Write)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: the log is missing", ErrCorrupt)
	}
	if n > 0 {
		if err := db.file.Sync(); err != nil {
			return err
		}
	}
	pos.Seq++
	db.log, err = wal.Create(db.fs, walDir, db.file.PageSize(), pos)
	return err
}

// fail stops the database. After a failed write or sync the kernel may have
// dropped dirty data, so nothing in memory can be trusted to match the disk.
func (db *DB) fail(err error) error {
	err = fmt.Errorf("%w: %w", ErrFailed, err)
	db.failed.CompareAndSwap(nil, &err)
	return *db.failed.Load()
}

func (db *DB) usable() error {
	if db.snaps.closed.Load() {
		return ErrClosed
	}
	if e := db.failed.Load(); e != nil {
		return *e
	}
	return nil
}

// Checkpoint copies all committed changes to the data file and empties the log.
func (db *DB) Checkpoint() error {
	db.writer.Lock()
	defer db.writer.Unlock()
	if err := db.usable(); err != nil {
		return err
	}
	return db.checkpoint()
}

// checkpoint requires writer to be held.
func (db *DB) checkpoint() error {
	if db.log.Size() == 0 {
		return nil
	}
	if err := db.pool.Flush(); err != nil {
		return db.fail(err)
	}
	log, err := db.log.Rotate()
	if err != nil {
		return db.fail(err)
	}
	db.log = log
	return nil
}

// Close waits for running transactions, checkpoints and closes the database.
func (db *DB) Close() error {
	db.writer.Lock()
	defer db.writer.Unlock()
	if !db.snaps.closeAndWait() {
		return ErrClosed
	}
	db.feeds.mu.Lock()
	db.feeds.tellWaiting()
	db.feeds.mu.Unlock()
	var err error
	if db.failed.Load() == nil {
		err = db.checkpoint()
	}
	return errors.Join(err, db.log.Close(), db.file.Close(), db.lock.Close())
}

type Stats struct {
	PageSize int
	Pages    uint64 // size of the data file in pages, once checkpointed
	LogBytes int64
	LastTx   uint64
	Cache    buffer.Stats
}

func (db *DB) Stats() (Stats, error) {
	db.writer.Lock()
	defer db.writer.Unlock()
	if err := db.usable(); err != nil {
		return Stats{}, err
	}
	meta, err := db.pool.Get(0)
	if err != nil {
		return Stats{}, err
	}
	return Stats{
		PageSize: db.file.PageSize(),
		Pages:    le.Uint64(meta[metaPages:]),
		LogBytes: db.log.Size(),
		LastTx:   db.log.Position().LastTx,
		Cache:    db.pool.Stats(),
	}, nil
}
