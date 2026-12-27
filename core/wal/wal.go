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
	"io"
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

// Commit appends a transaction and syncs it. After an error the outcome is
// unknown until recovery, and the log must not be used again.
func (l *Log) Commit(changes []Change) error {
	tx := l.pos.LastTx + 1
	buf := l.buf[:0]
	var zeroHdr [recHeader]byte
	rec := func(kind byte, payload []byte) {
		at := len(buf)
		buf = append(buf, zeroHdr[:]...)
		buf = append(buf, payload...)
		r := buf[at:]
		le.PutUint32(r[4:], uint32(len(payload)))
		le.PutUint64(r[8:], l.pos.LSN+uint64(at))
		le.PutUint64(r[16:], tx)
		r[24] = kind
		le.PutUint32(r, page.Checksum(r[4:]))
	}
	for _, c := range changes {
		if c.Base != nil && l.imaged[c.New.ID()] {
			if d := diff(c.Base, c.New); len(d) < len(c.New)/2 {
				rec(kindDelta, d)
				continue
			}
		}
		rec(kindImage, c.New)
	}
	rec(kindCommit, nil)
	if cap(buf) <= 4<<20 {
		l.buf = buf[:0]
	} else {
		l.buf = nil
	}
	if _, err := l.f.WriteAt(buf, segHeader+l.Size()); err != nil {
		return fmt.Errorf("append to log: %w", err)
	}
	if err := l.f.Sync(); err != nil {
		return fmt.Errorf("sync log: %w", err)
	}
	for _, c := range changes {
		l.imaged[c.New.ID()] = true
	}
	l.pos.LSN += uint64(len(buf))
	l.pos.LastTx = tx
	return nil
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

// Replay returns the latest committed version of every page in the log, and the
// position just after the last committed transaction. found is false if there
// are no segments.
func Replay(fs vfs.FS, dir string, pageSize int) (pages map[page.ID]page.Page, end Position, found bool, err error) {
	seqs, err := segments(fs, dir)
	if err != nil || len(seqs) == 0 {
		return nil, end, false, err
	}
	pages = map[page.ID]page.Page{}
	for i, seq := range seqs {
		start, data, err := readSegment(fs, dir, seq, pageSize)
		if err != nil {
			return nil, end, true, err
		}
		if i > 0 && (start.Seq != end.Seq+1 || start.LSN != end.LSN || start.LastTx != end.LastTx) {
			return nil, end, true, fmt.Errorf("%w: log segment %d does not continue segment %d", page.ErrCorrupt, seq, end.Seq)
		}
		if end, err = replaySegment(start, data, pageSize, pages); err != nil {
			return nil, end, true, fmt.Errorf("log segment %d: %w", seq, err)
		}
	}
	for id, p := range pages {
		if err := p.Verify(id); err != nil {
			return nil, end, true, fmt.Errorf("replayed log: %w", err)
		}
	}
	return pages, end, true, nil
}

func readSegment(fs vfs.FS, dir string, seq uint64, pageSize int) (Position, []byte, error) {
	var pos Position
	f, err := fs.Open(filepath.Join(dir, segName(seq)))
	if err != nil {
		return pos, nil, err
	}
	defer f.Close()
	size, err := f.Size()
	if err != nil {
		return pos, nil, err
	}
	b := make([]byte, size)
	if n, err := f.ReadAt(b, 0); err != nil && !(errors.Is(err, io.EOF) && n == len(b)) {
		return pos, nil, err
	}
	if len(b) < segHeader || string(b[:8]) != magic || le.Uint32(b[40:]) != page.Checksum(b[:40]) {
		return pos, nil, fmt.Errorf("%w: log segment %d has a bad header", page.ErrCorrupt, seq)
	}
	if v := le.Uint32(b[8:]); v != version {
		return pos, nil, fmt.Errorf("log segment %d has unsupported version %d", seq, v)
	}
	if n := le.Uint32(b[12:]); n != uint32(pageSize) {
		return pos, nil, fmt.Errorf("%w: log segment %d is for page size %d, not %d", page.ErrCorrupt, seq, n, pageSize)
	}
	pos = Position{Seq: le.Uint64(b[32:]), LSN: le.Uint64(b[16:]), LastTx: le.Uint64(b[24:])}
	if pos.Seq != seq {
		return pos, nil, fmt.Errorf("%w: log segment %d claims to be %d", page.ErrCorrupt, seq, pos.Seq)
	}
	return pos, b[segHeader:], nil
}

type record struct {
	kind    byte
	tx      uint64
	payload []byte
}

// parse decodes the record at b[off:], whose LSN must be lsn.
func parse(b []byte, off int, lsn uint64) (record, bool) {
	r := b[off:]
	if len(r) < recHeader || le.Uint64(r[8:]) != lsn {
		return record{}, false
	}
	n := int(le.Uint32(r[4:]))
	if n > len(r)-recHeader || le.Uint32(r) != page.Checksum(r[4:recHeader+n]) {
		return record{}, false
	}
	return record{r[24], le.Uint64(r[16:]), r[recHeader : recHeader+n]}, true
}

func replaySegment(start Position, b []byte, pageSize int, pages map[page.ID]page.Page) (Position, error) {
	end := start
	var open []record // records of the transaction being read
	for off := 0; off < len(b); {
		r, ok := parse(b, off, start.LSN+uint64(off))
		if !ok {
			for i := off + 1; i < len(b); i++ {
				if later, ok := parse(b, i, start.LSN+uint64(i)); ok && later.tx > end.LastTx+1 {
					return end, fmt.Errorf("%w: damaged record at LSN %d precedes transaction %d",
						page.ErrCorrupt, start.LSN+uint64(off), later.tx)
				}
			}
			return end, nil // torn tail of a transaction that was never acknowledged
		}
		if r.tx != end.LastTx+1 {
			return end, fmt.Errorf("%w: transaction %d follows %d", page.ErrCorrupt, r.tx, end.LastTx)
		}
		off += recHeader + len(r.payload)
		if r.kind != kindCommit {
			open = append(open, r)
			continue
		}
		for _, r := range open {
			if err := apply(r, pageSize, pages); err != nil {
				return end, err
			}
		}
		open = open[:0]
		end.LastTx = r.tx
		end.LSN = start.LSN + uint64(off)
	}
	return end, nil
}

func apply(r record, pageSize int, pages map[page.ID]page.Page) error {
	switch r.kind {
	case kindImage:
		if len(r.payload) != pageSize {
			return fmt.Errorf("%w: page image of %d bytes", page.ErrCorrupt, len(r.payload))
		}
		p := page.Page(r.payload).Clone()
		pages[p.ID()] = p
		return nil
	case kindDelta:
		if len(r.payload) < 8 {
			return fmt.Errorf("%w: short delta", page.ErrCorrupt)
		}
		id := page.ID(le.Uint64(r.payload))
		p, ok := pages[id]
		if !ok {
			return fmt.Errorf("%w: delta for page %d has no base image", page.ErrCorrupt, id)
		}
		if err := patch(p, r.payload[8:]); err != nil {
			return fmt.Errorf("%w: page %d: %v", page.ErrCorrupt, id, err)
		}
		return nil
	}
	return fmt.Errorf("%w: unknown record kind %d", page.ErrCorrupt, r.kind)
}
