package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/storage"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/core/wal"
)

// Backup writes everything the transaction sees to a new database in dir, which must
// be empty or not exist, and returns its size in bytes. Others can read and write
// meanwhile. The copy can be opened once Backup returns nil; what an interrupted one
// leaves is refused. A nil key encrypts the copy like the database itself, and an
// empty one does not encrypt it.
func (tx *Tx) Backup(dir string, key []byte) (int64, error) {
	if err := tx.check(false); err != nil {
		return 0, err
	}
	if tx.writable {
		return 0, errors.New("a backup needs a read transaction")
	}
	if key == nil {
		key = tx.db.opts.Key
	}
	to, err := withKey(tx.db.base, key)
	if err != nil {
		return 0, err
	}
	walDir := filepath.Join(dir, walName)
	for _, d := range []string{dir, walDir} {
		if names, err := to.List(d); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return 0, err
		} else if len(names) > 0 {
			return 0, fmt.Errorf("%s is not empty, so nothing was written", dir)
		}
	}
	if err := to.MkdirAll(walDir); err != nil {
		return 0, err
	}
	meta, err := pager{tx}.Page(0)
	if err != nil {
		return 0, err
	}
	size, pages := len(meta), le.Uint64(meta[metaPages:])
	path := filepath.Join(dir, dataName)
	f, err := to.Create(path + ".tmp")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	s := storage.New(f, size)
	lsn := uint64(0)
	for id := range pages {
		p, err := pager{tx}.Page(page.ID(id))
		if err != nil {
			return 0, err
		}
		if err := s.Write(p); err != nil {
			return 0, err
		}
		lsn = max(lsn, p.LSN())
	}
	if err := s.Sync(); err != nil {
		return 0, err
	}
	// Until the data has its name, this log marks the copy as unfinished.
	log, err := wal.Create(to, walDir, size, wal.Position{Seq: 1, LSN: lsn + 1, LastTx: tx.snapTx})
	if err != nil {
		return 0, err
	}
	if err := log.Close(); err != nil {
		return 0, err
	}
	if err := to.Rename(path+".tmp", path); err != nil {
		return 0, err
	}
	return int64(pages) * int64(size), to.SyncDir(dir)
}

func withKey(base vfs.FS, key []byte) (vfs.FS, error) {
	if len(key) == 0 {
		return base, nil
	}
	return vfs.Encrypt(base, key)
}
