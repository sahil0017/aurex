package engine

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/sahil0017/aurex/core/vfs"
)

// compactName is a folder inside the database's, holding the new copy while it is made.
const compactName = "compact"

// compactBatch is about how many bytes are copied in each transaction.
const compactBatch = 8 << 20

// Compact rewrites the database in dir without the space that is free or that pages keep
// for later, and returns the size of its data file before and after. Nothing else can
// have the database open. If it is interrupted, the database is as it was.
func Compact(dir string, opts Options) (before, after int64, err error) {
	from, err := Open(dir, opts) // which also removes what an interrupted Compact left
	if err != nil {
		return 0, 0, err
	}
	before, err = from.compactInto(filepath.Join(dir, compactName))
	if err != nil {
		return 0, 0, errors.Join(err, removeCompact(from.base, dir), from.Close())
	}
	// Close all but the lock, which keeps others out until the end.
	from.writer.Lock()
	defer from.writer.Unlock()
	from.snaps.closeAndWait()
	defer func() { err = errors.Join(err, from.lock.Close()) }()
	if err := errors.Join(from.log.Close(), from.file.Close()); err != nil {
		return 0, 0, err
	}
	// Until here nothing has touched the database. This replaces it in one step.
	path, temp := filepath.Join(dir, dataName), filepath.Join(dir, compactName)
	if err := from.fs.Rename(filepath.Join(temp, dataName), path); err != nil {
		return 0, 0, err
	}
	if err := from.fs.SyncDir(dir); err != nil {
		return 0, 0, err
	}
	f, err := from.fs.Open(path)
	if err != nil {
		return 0, 0, err
	}
	after, err = f.Size()
	return before, after, errors.Join(err, f.Close(), removeCompact(from.base, dir))
}

// Size is the size of the data file once it holds everything written.
func (db *DB) Size() (int64, error) {
	if err := db.Checkpoint(); err != nil {
		return 0, err
	}
	return db.file.Size()
}

// compactInto makes the copy, and returns the present size. It leaves the log empty, so
// that the data file alone is the database.
func (db *DB) compactInto(temp string) (int64, error) {
	size, err := db.Size()
	if err != nil {
		return 0, err
	}
	o := db.opts
	o.PageSize = db.file.PageSize()
	to, err := Open(temp, o)
	if err != nil {
		return 0, err
	}
	err = db.View(func(tx *Tx) error { return copyAll(tx, to) })
	if err == nil {
		var format int
		if format, err = db.Format(); err == nil {
			err = to.require(format)
		}
	}
	return size, errors.Join(err, to.Close())
}

// copyAll writes every collection in key order, which fills the pages.
func copyAll(tx *Tx, to *DB) error {
	names, err := tx.collections("")
	if err != nil {
		return err
	}
	w, err := to.Begin(true)
	if err != nil {
		return err
	}
	defer func() { w.Rollback() }()
	size := 0
	for _, name := range names {
		c, err := tx.Collection(name)
		if err != nil {
			return err
		}
		out, err := w.CreateCollection(name)
		if err != nil {
			return err
		}
		err = c.Each(nil, nil, func(k, v []byte) error {
			if size >= compactBatch {
				if err := w.Commit(); err != nil {
					return err
				}
				next, err := to.Begin(true)
				if err != nil {
					return err
				}
				w, size = next, 0
				if out, err = w.Collection(name); err != nil {
					return err
				}
			}
			size += len(k) + len(v)
			return out.Put(k, v)
		})
		if err != nil {
			return fmt.Errorf("collection %q: %w", name, err)
		}
	}
	return w.Commit()
}

// removeCompact deletes the folder an unfinished Compact used, if there is one.
func removeCompact(fs vfs.FS, dir string) error {
	temp := filepath.Join(dir, compactName)
	for _, d := range []string{filepath.Join(temp, walName), temp} {
		names, err := fs.List(d)
		if err != nil {
			continue // it does not exist
		}
		for _, n := range names {
			if err := fs.Remove(filepath.Join(d, n)); err != nil {
				return err
			}
		}
		_ = fs.Remove(d) // an empty folder does no harm
	}
	return nil
}
