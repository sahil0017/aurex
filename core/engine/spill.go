package engine

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/vfs"
)

// A transaction keeps the pages it has changed in memory. If there are many, those not used
// lately are written to a file of its own, to be read back when needed and when it commits.
// The file means nothing to anyone else: it is never synced, a rollback deletes it, and so
// does opening the database after a crash.

const (
	spillPrefix = "changes-"
	spillSuffix = ".tmp"
)

type spill struct {
	f     vfs.File
	path  string
	slots int64 // places for a page in the file
}

// shadow is a page that a transaction has changed.
type shadow struct {
	base  page.Page // as it was, or nil if that is not at hand
	p     page.Page // as it is, or nil if it is only in the file
	added bool      // there was none before
	used  bool      // lately
	saved bool      // p is as in the file
	slot  int64     // its place in the file, counting from 1, or 0
	sum   uint32    // of what is in the file
}

// keep puts a page among those in memory.
func (tx *Tx) keep(id page.ID, s *shadow) {
	s.used = true
	tx.shadows[id] = s
	tx.near = append(tx.near, id)
}

// fetch returns a changed page. Unless it is to be changed again, it is not kept in memory
// if that is full.
func (tx *Tx) fetch(id page.ID, s *shadow, change bool) (page.Page, error) {
	if s.p != nil {
		s.used = true
		s.saved = s.saved && !change
		return s.p, nil
	}
	p, err := tx.bringBack(s)
	if err != nil {
		return nil, err
	}
	if change || len(tx.near) < tx.db.opts.TxPages {
		s.p, s.saved = p, !change
		tx.keep(id, s)
	}
	return p, nil
}

// bringBack reads a page from the file.
func (tx *Tx) bringBack(s *shadow) (page.Page, error) {
	p := make(page.Page, tx.db.file.PageSize())
	if _, err := tx.spill.f.ReadAt(p, (s.slot-1)*int64(len(p))); err != nil {
		return nil, fmt.Errorf("read a page set aside by the transaction: %w", err)
	}
	if page.Checksum(p) != s.sum {
		return nil, fmt.Errorf("%w: a page set aside by the transaction", ErrCorrupt)
	}
	return p, nil
}

// original returns a page as it was before the transaction, or nil if there was none.
func (tx *Tx) original(id page.ID, s *shadow) (page.Page, error) {
	if s.base != nil || s.added {
		return s.base, nil
	}
	return tx.db.pool.GetAt(id, tx.snapTx)
}

// Rest sets pages aside if there are too many in memory. The buffers they were in are left
// as they are, as something may still be reading them.
func (g pager) Rest() error {
	tx := g.tx
	most := tx.db.opts.TxPages
	if len(tx.near) <= most {
		return nil
	}
	if tx.spill == nil {
		if err := tx.startSpill(); err != nil {
			return err
		}
	}
	// Those used since the last time stay, unless that leaves too many.
	for left := len(tx.near); left > most*3/4; {
		kept := tx.near[:0]
		for _, id := range tx.near {
			s := tx.shadows[id]
			if s.used || left <= most*3/4 {
				s.used = false
				kept = append(kept, id)
				continue
			}
			if err := tx.setAside(s); err != nil {
				return err
			}
			left--
		}
		tx.near = kept
	}
	return nil
}

func (tx *Tx) startSpill() error {
	path := filepath.Join(tx.db.dir, fmt.Sprintf("%s%d%s", spillPrefix, tx.db.spills.Add(1), spillSuffix))
	f, err := tx.db.fs.Create(path)
	if err != nil {
		return fmt.Errorf("set aside pages of a large transaction: %w", err)
	}
	tx.spill = &spill{f: f, path: path}
	return nil
}

func (tx *Tx) setAside(s *shadow) error {
	if !s.saved {
		if s.slot == 0 {
			tx.spill.slots++
			s.slot = tx.spill.slots
		}
		if _, err := tx.spill.f.WriteAt(s.p, (s.slot-1)*int64(len(s.p))); err != nil {
			return fmt.Errorf("set aside pages of a large transaction: %w", err)
		}
		s.sum = page.Checksum(s.p)
	}
	s.p, s.base = nil, nil
	return nil
}

// endSpill deletes the file. If that fails, opening the database does it.
func (tx *Tx) endSpill() {
	if tx.spill != nil {
		_ = tx.spill.f.Close()
		_ = tx.db.fs.Remove(tx.spill.path)
		tx.spill = nil
	}
}

// removeSpills deletes what transactions left when the database last stopped.
func removeSpills(fs vfs.FS, dir string, names []string) error {
	for _, n := range names {
		if strings.HasPrefix(n, spillPrefix) && strings.HasSuffix(n, spillSuffix) {
			if err := fs.Remove(filepath.Join(dir, n)); err != nil {
				return err
			}
		}
	}
	return nil
}
