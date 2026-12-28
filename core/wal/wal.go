// Package wal is the redo-only write-ahead log.
//
// The log is a sequence of segment files. A checkpoint starts a new segment and
// deletes the old one, so normally exactly one exists. Within a segment, the
// first record for any page is a full image; later ones may be deltas. Replay
// therefore never reads the data file, which makes torn page writes harmless.
//
// Segment header (44 bytes):
//
//	0 magic "AUREXWAL" | 8 u32 version | 12 u32 page size | 16 u64 start LSN
//	24 u64 last committed txid before this segment | 32 u64 sequence | 40 u32 crc
//
// Record (25-byte header, then payload):
//
//	0 u32 crc of the rest | 4 u32 payload length | 8 u64 LSN | 16 u64 txid | 24 u8 kind
//
// Transactions are numbered consecutively and each is synced before the next is
// written. So a damaged record is a torn tail only if nothing from a later
// transaction follows it; otherwise acknowledged data has been lost and replay
// reports corruption instead of silently truncating history.
package wal

import (
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
	"path/filepath"
	"strings"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/vfs"
)

const (
	segHeader = 44
	recHeader = 25
	version   = 1
	magic     = "AUREXWAL"
	suffix    = ".wal"

	kindImage  = 1
	kindDelta  = 2
	kindCommit = 3

	// Unequal runs closer than this are logged as one, as a run costs 4 bytes.
	mergeGap = 8
)

var le = binary.LittleEndian

// Log is the active segment. It is not safe for concurrent use.
type Log struct {
	fs       vfs.FS
	dir      string
	f        vfs.File
	pageSize int
	pos      Position
	start    uint64
	imaged   map[page.ID]bool // pages with a full image in this segment
	buf      []byte           // reusable commit scratch buffer
}

// Position identifies a point in the log's history.
type Position struct {
	Seq    uint64 // segment sequence number
	LSN    uint64 // where the next record goes
	LastTx uint64 // last committed transaction
}

// Change is one page modified by a transaction. Base is the previous committed
// version, or nil for a page that has none. New must be sealed.
type Change struct{ Base, New page.Page }

func segName(seq uint64) string { return fmt.Sprintf("%016d%s", seq, suffix) }

// Create durably starts a segment at pos and deletes all older segments.
func Create(fs vfs.FS, dir string, pageSize int, pos Position) (*Log, error) {
	old, err := segments(fs, dir)
	if err != nil {
		return nil, err
	}
	h := make([]byte, segHeader)
	copy(h, magic)
	le.PutUint32(h[8:], version)
	le.PutUint32(h[12:], uint32(pageSize))
	le.PutUint64(h[16:], pos.LSN)
	le.PutUint64(h[24:], pos.LastTx)
	le.PutUint64(h[32:], pos.Seq)
	le.PutUint32(h[40:], page.Checksum(h[:40]))

	// Rename only once synced, so a segment with a bad header is never a crash
	// artefact and can be treated as corruption.
	path := filepath.Join(dir, segName(pos.Seq))
	f, err := fs.Create(path + ".tmp")
	if err != nil {
		return nil, err
	}
	if _, err = f.WriteAt(h, 0); err == nil {
		if err = f.Sync(); err == nil {
			if err = fs.Rename(path+".tmp", path); err == nil {
				err = fs.SyncDir(dir)
			}
		}
	}
	// Oldest first, each made durable, so a crash cannot leave a gap.
	for _, s := range old {
		if err == nil && s < pos.Seq {
			if err = fs.Remove(filepath.Join(dir, segName(s))); err == nil {
				err = fs.SyncDir(dir)
			}
		}
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("start log segment %d: %w", pos.Seq, err)
	}
	return &Log{fs: fs, dir: dir, f: f, pageSize: pageSize, pos: pos, start: pos.LSN, imaged: map[page.ID]bool{}}, nil
}

func (l *Log) Position() Position { return l.pos }

// Size is the number of record bytes in the current segment.
func (l *Log) Size() int64 { return int64(l.pos.LSN - l.start) }

func (l *Log) Close() error { return l.f.Close() }

// Rotate starts the next segment. All logged pages must be durable in the data
// file. The receiver must not be used afterwards.
func (l *Log) Rotate() (*Log, error) {
	next := l.pos
	next.Seq++
	n, err := Create(l.fs, l.dir, l.pageSize, next)
	if err != nil {
		return nil, err
	}
	return n, l.f.Close()
}

// chunk is about how much of a transaction is collected before it is written.
const chunk = 4 << 20

// Commit appends a transaction and syncs it, unless it has no changes. It reports whether
// it had any. After an error the outcome is unknown until recovery, and the log must not be
// used again, unless nothing was written, as when the first change is an error.
//
// A large transaction is written in parts. Until the last, which says that it is whole, is
// on the disk, recovery takes the others for what is left of one that was interrupted.
func (l *Log) Commit(changes iter.Seq2[Change, error]) (any bool, err error) {
	tx := l.pos.LastTx + 1
	buf := l.buf[:0]
	written := 0
	var ids []page.ID
	var zeroHdr [recHeader]byte
	rec := func(kind byte, payload []byte) {
		at := len(buf)
		buf = append(buf, zeroHdr[:]...)
		buf = append(buf, payload...)
		r := buf[at:]
		le.PutUint32(r[4:], uint32(len(payload)))
		le.PutUint64(r[8:], l.pos.LSN+uint64(written+at))
		le.PutUint64(r[16:], tx)
		r[24] = kind
		le.PutUint32(r, page.Checksum(r[4:]))
	}
	write := func() error {
		if _, err := l.f.WriteAt(buf, segHeader+l.Size()+int64(written)); err != nil {
			return fmt.Errorf("append to log: %w", err)
		}
		written += len(buf)
		buf = buf[:0]
		return nil
	}
	for c, err := range changes {
		if err != nil {
			return true, err
		}
		ids = append(ids, c.New.ID())
		if c.Base != nil && l.imaged[c.New.ID()] {
			if d := diff(c.Base, c.New); len(d) < len(c.New)/2 {
				rec(kindDelta, d)
				continue
			}
		}
		rec(kindImage, c.New)
		if len(buf) >= chunk {
			if err := write(); err != nil {
				return true, err
			}
		}
	}
	if len(ids) == 0 {
		return false, nil
	}
	rec(kindCommit, nil)
	if err := write(); err != nil {
		return true, err
	}
	if cap(buf) <= 2*chunk {
		l.buf = buf
	}
	if err := l.f.Sync(); err != nil {
		return true, fmt.Errorf("sync log: %w", err)
	}
	for _, id := range ids {
		l.imaged[id] = true
	}
	l.pos.LSN += uint64(written)
	l.pos.LastTx = tx
	return true, nil
}

// diff encodes a page id followed by {u16 offset, u16 length, bytes} runs.
func diff(a, b page.Page) []byte {
	out := le.AppendUint64(make([]byte, 0, 1024), uint64(b.ID()))
	for i := 0; i < len(b); {
		if i+8 <= len(b) && le.Uint64(a[i:]) == le.Uint64(b[i:]) {
			i += 8
			continue
		}
		if a[i] == b[i] {
			i++
			continue
		}
		end := i + 1 // one past the last differing byte
		for j := end; j < len(b) && j-end < mergeGap; j++ {
			if a[j] != b[j] {
				end = j + 1
			}
		}
		out = le.AppendUint16(out, uint16(i))
		out = le.AppendUint16(out, uint16(end-i))
		out = append(out, b[i:end]...)
		i = end
	}
	return out
}

func patch(p page.Page, runs []byte) error {
	for len(runs) > 0 {
		if len(runs) < 4 {
			return errors.New("truncated delta")
		}
		off, n := int(le.Uint16(runs)), int(le.Uint16(runs[2:]))
		runs = runs[4:]
		if n > len(runs) || off+n > len(p) {
			return errors.New("delta out of range")
		}
		copy(p[off:], runs[:n])
		runs = runs[n:]
	}
	return nil
}

func segments(fs vfs.FS, dir string) ([]uint64, error) {
	names, err := fs.List(dir)
	if err != nil {
		return nil, err
	}
	var out []uint64
	for _, n := range names { // zero-padded, so sorted by sequence
		var seq uint64
		if !strings.HasSuffix(n, suffix) {
			continue
		}
		if _, err := fmt.Sscanf(n, "%d"+suffix, &seq); err != nil || segName(seq) != n {
			return nil, fmt.Errorf("%w: unexpected file %q in log directory", page.ErrCorrupt, n)
		}
		out = append(out, seq)
	}
	return out, nil
}
