package wal

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/vfs"
)

// Replay calls each, in order of id, with the latest committed version of every page in the
// log. It returns the position just after the last committed transaction, and how many
// pages there are. found is false if there are no segments.
//
// It reads the log twice: once to check it and to find where each page is, and again to
// put the pages together one at a time. So it needs little memory, however long the log
// is. Nothing is passed to each unless every record needed is whole.
func Replay(fs vfs.FS, dir string, pageSize int, each func(page.Page) error) (end Position, n int, found bool, err error) {
	seqs, err := segments(fs, dir)
	if err != nil || len(seqs) == 0 {
		return end, 0, false, err
	}
	// The records that make up each page: a full image, and what changed it since.
	pages := map[page.ID][]place{}
	for i, seq := range seqs {
		s, err := openSegment(fs, dir, seq, pageSize)
		if err != nil {
			return end, 0, true, err
		}
		defer s.f.Close()
		if i > 0 && (s.start.Seq != end.Seq+1 || s.start.LSN != end.LSN || s.start.LastTx != end.LastTx) {
			return end, 0, true, fmt.Errorf("%w: log segment %d does not continue segment %d", page.ErrCorrupt, seq, end.Seq)
		}
		if end, err = s.scan(pages); err != nil {
			return end, 0, true, fmt.Errorf("log segment %d: %w", seq, err)
		}
	}
	if each == nil {
		return end, len(pages), true, nil
	}
	for _, id := range slices.Sorted(maps.Keys(pages)) {
		p, err := assemble(id, pages[id])
		if err != nil {
			return end, 0, true, fmt.Errorf("replayed log: %w", err)
		}
		if err := each(p); err != nil {
			return end, 0, true, err
		}
	}
	return end, len(pages), true, nil
}

// place is where the payload of a record is.
type place struct {
	s   *segment
	off int64
	n   int
}

func assemble(id page.ID, from []place) (page.Page, error) {
	var p page.Page
	for i, at := range from {
		b := make([]byte, at.n)
		if err := at.s.read(b, at.off); err != nil {
			return nil, err
		}
		if i == 0 {
			p = b
		} else if err := patch(p, b[8:]); err != nil {
			return nil, fmt.Errorf("%w: page %d: %v", page.ErrCorrupt, id, err)
		}
	}
	return p, p.Verify(id)
}

// segment is one that is being read, through a window that moves along it. Offsets are
// from the end of its header.
type segment struct {
	f        vfs.File
	pageSize int
	start    Position
	size     int64
	window   []byte
	at       int64 // where the window is
}

const windowSize = 1 << 20

func (s *segment) read(b []byte, off int64) error {
	if n, err := s.f.ReadAt(b, segHeader+off); err != nil && !(errors.Is(err, io.EOF) && n == len(b)) {
		return err
	}
	return nil
}

// bytes returns n bytes, which must be in the segment. They are valid until the next call.
func (s *segment) bytes(off int64, n int) ([]byte, error) {
	if off < s.at || off+int64(n) > s.at+int64(len(s.window)) {
		want := int(min(int64(max(n, windowSize)), s.size-off))
		s.window = slices.Grow(s.window[:0], want)[:want]
		s.at = off
		if err := s.read(s.window, off); err != nil {
			s.window = nil
			return nil, err
		}
	}
	return s.window[off-s.at:][:n], nil
}

func openSegment(fs vfs.FS, dir string, seq uint64, pageSize int) (*segment, error) {
	f, err := fs.Open(filepath.Join(dir, segName(seq)))
	if err != nil {
		return nil, err
	}
	s := &segment{f: f, pageSize: pageSize}
	if err := s.header(seq); err != nil {
		f.Close()
		return nil, err
	}
	return s, nil
}

func (s *segment) header(seq uint64) error {
	size, err := s.f.Size()
	if err != nil {
		return err
	}
	b := make([]byte, segHeader)
	if size >= segHeader {
		if err := s.read(b, -segHeader); err != nil {
			return err
		}
	}
	if string(b[:8]) != magic || le.Uint32(b[40:]) != page.Checksum(b[:40]) {
		return fmt.Errorf("%w: log segment %d has a bad header", page.ErrCorrupt, seq)
	}
	if v := le.Uint32(b[8:]); v != version {
		return fmt.Errorf("log segment %d has unsupported version %d", seq, v)
	}
	if n := le.Uint32(b[12:]); n != uint32(s.pageSize) {
		return fmt.Errorf("%w: log segment %d is for page size %d, not %d", page.ErrCorrupt, seq, n, s.pageSize)
	}
	s.size = size - segHeader
	s.start = Position{Seq: le.Uint64(b[32:]), LSN: le.Uint64(b[16:]), LastTx: le.Uint64(b[24:])}
	if s.start.Seq != seq {
		return fmt.Errorf("%w: log segment %d claims to be %d", page.ErrCorrupt, seq, s.start.Seq)
	}
	return nil
}

type record struct {
	kind    byte
	tx      uint64
	payload []byte
}

// parse decodes the record at off, if there is a whole one.
func (s *segment) parse(off int64) (r record, ok bool, err error) {
	if s.size-off < recHeader {
		return r, false, nil
	}
	b, err := s.bytes(off, recHeader)
	if err != nil || le.Uint64(b[8:]) != s.start.LSN+uint64(off) {
		return r, false, err
	}
	// No record is longer than a page and its id, so a longer one is damaged.
	n := int64(le.Uint32(b[4:]))
	if n > s.size-off-recHeader || n > int64(s.pageSize)+8 {
		return r, false, nil
	}
	if b, err = s.bytes(off, recHeader+int(n)); err != nil || le.Uint32(b) != page.Checksum(b[4:]) {
		return r, false, err
	}
	return record{b[24], le.Uint64(b[16:]), b[recHeader:]}, true, nil
}

// scan adds the records of committed transactions to pages.
func (s *segment) scan(pages map[page.ID][]place) (Position, error) {
	type change struct {
		id    page.ID
		image bool
		at    place
	}
	end := s.start
	var open []change // by the transaction being read
	for off := int64(0); off < s.size; {
		r, ok, err := s.parse(off)
		if err != nil {
			return end, err
		}
		if !ok {
			for i := off + 1; i < s.size; i++ {
				if later, ok, err := s.parse(i); err != nil {
					return end, err
				} else if ok && later.tx > end.LastTx+1 {
					return end, fmt.Errorf("%w: damaged record at LSN %d precedes transaction %d",
						page.ErrCorrupt, s.start.LSN+uint64(off), later.tx)
				}
			}
			return end, nil // torn tail of a transaction that was never acknowledged
		}
		if r.tx != end.LastTx+1 {
			return end, fmt.Errorf("%w: transaction %d follows %d", page.ErrCorrupt, r.tx, end.LastTx)
		}
		at := place{s, off + recHeader, len(r.payload)}
		off += recHeader + int64(len(r.payload))
		switch r.kind {
		case kindImage:
			if len(r.payload) != s.pageSize {
				return end, fmt.Errorf("%w: page image of %d bytes", page.ErrCorrupt, len(r.payload))
			}
			open = append(open, change{page.Page(r.payload).ID(), true, at})
		case kindDelta:
			if len(r.payload) < 8 {
				return end, fmt.Errorf("%w: short delta", page.ErrCorrupt)
			}
			open = append(open, change{page.ID(le.Uint64(r.payload)), false, at})
		case kindCommit:
			for _, c := range open {
				if c.image {
					pages[c.id] = append(pages[c.id][:0], c.at)
				} else if pages[c.id] == nil {
					return end, fmt.Errorf("%w: delta for page %d has no base image", page.ErrCorrupt, c.id)
				} else {
					pages[c.id] = append(pages[c.id], c.at)
				}
			}
			open = open[:0]
			end.LastTx = r.tx
			end.LSN = s.start.LSN + uint64(off)
		default:
			return end, fmt.Errorf("%w: unknown record kind %d", page.ErrCorrupt, r.kind)
		}
	}
	return end, nil
}
