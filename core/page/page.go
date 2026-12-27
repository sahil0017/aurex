// Package page defines the on-disk page: a fixed header followed, for tree
// pages, by a slot array growing up and cells growing down.
//
//	0   u32 checksum (CRC-32C of the page from byte 4)
//	4   u8  type
//	5   u8  reserved
//	6   u16 slot count
//	8   u64 page id
//	16  u64 LSN of the transaction that last changed the page
//	24  u16 offset of the lowest cell
//	26  u16 bytes lost to removed cells
//	28  u32 slot of the latest insertion, plus one, as a hint for splitting; may be stale
//	32  u64 link (meaning depends on type)
//	40  slots: {u16 offset, u16 length} ...
//
// All integers are little-endian.
package page

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"sync"
)

type ID uint64

type Type uint8

const (
	Meta     Type = 1
	Leaf     Type = 2 // link unused
	Internal Type = 3 // link is the leftmost child
	Overflow Type = 4 // link is the next page of the value, or 0
	Free     Type = 5 // link is the next free page, or 0
)

const (
	HeaderSize = 40
	SlotSize   = 4
	MinSize    = 4096
	MaxSize    = 32768 // offsets are 16-bit
)

// ErrCorrupt reports data on disk that fails validation.
var ErrCorrupt = errors.New("corrupt data")

var (
	le    = binary.LittleEndian
	table = crc32.MakeTable(crc32.Castagnoli)
)

// Checksum is CRC-32C, used for both pages and log records.
func Checksum(b []byte) uint32 { return crc32.Checksum(b, table) }

func ValidSize(n int) bool { return n >= MinSize && n <= MaxSize && n&(n-1) == 0 }

type Page []byte

func New(size int, id ID, t Type) Page {
	p := make(Page, size)
	p.Reset(id, t)
	return p
}

// Reset clears the page to an empty one.
func (p Page) Reset(id ID, t Type) {
	clear(p)
	p[4] = byte(t)
	p.SetID(id)
	le.PutUint16(p[24:], uint16(len(p)))
}

func (p Page) Clone() Page     { return append(Page(nil), p...) }
func (p Page) Type() Type      { return Type(p[4]) }
func (p Page) ID() ID          { return ID(le.Uint64(p[8:])) }
func (p Page) SetID(id ID)     { le.PutUint64(p[8:], uint64(id)) }
func (p Page) LSN() uint64     { return le.Uint64(p[16:]) }
func (p Page) SetLSN(l uint64) { le.PutUint64(p[16:], l) }
func (p Page) Link() ID        { return ID(le.Uint64(p[32:])) }
func (p Page) SetLink(id ID)   { le.PutUint64(p[32:], uint64(id)) }
func (p Page) Count() int      { return int(le.Uint16(p[6:])) }
func (p Page) Latest() int     { return int(le.Uint32(p[28:])) - 1 }
func (p Page) SetLatest(i int) { le.PutUint32(p[28:], uint32(i+1)) }
func (p Page) Body() []byte    { return p[HeaderSize:] }

func (p Page) cellStart() int { return int(le.Uint16(p[24:])) }
func (p Page) garbage() int   { return int(le.Uint16(p[26:])) }

func (p Page) slot(i int) []byte { return p[HeaderSize+i*SlotSize:][:SlotSize] }

// Cell returns the bytes of cell i, aliasing the page.
func (p Page) Cell(i int) []byte {
	s := p.slot(i)
	off, n := int(le.Uint16(s)), int(le.Uint16(s[2:]))
	return p[off : off+n : off+n]
}

func (p Page) contiguous() int { return p.cellStart() - HeaderSize - p.Count()*SlotSize }

// Capacity is the space available for slots and cells in an empty page.
func (p Page) Capacity() int { return len(p) - HeaderSize }

// Used is the space taken by live slots and cells.
func (p Page) Used() int { return p.Capacity() - p.contiguous() - p.garbage() }

// Insert places cell at slot i, shifting later slots. It reports false, leaving
// the page unchanged, if there is no room. cell must not alias the page.
func (p Page) Insert(i int, cell []byte) bool {
	need := len(cell) + SlotSize
	if need > p.contiguous()+p.garbage() {
		return false
	}
	if need > p.contiguous() {
		p.compact()
	}
	off := p.cellStart() - len(cell)
	copy(p[off:], cell)
	n := p.Count()
	copy(p[HeaderSize+(i+1)*SlotSize:HeaderSize+(n+1)*SlotSize], p[HeaderSize+i*SlotSize:])
	s := p.slot(i)
	le.PutUint16(s, uint16(off))
	le.PutUint16(s[2:], uint16(len(cell)))
	le.PutUint16(p[6:], uint16(n+1))
	le.PutUint16(p[24:], uint16(off))
	return true
}

// Remove deletes slot i.
func (p Page) Remove(i int) {
	n := p.Count()
	le.PutUint16(p[26:], uint16(p.garbage()+len(p.Cell(i))))
	copy(p[HeaderSize+i*SlotSize:], p[HeaderSize+(i+1)*SlotSize:HeaderSize+n*SlotSize])
	le.PutUint16(p[6:], uint16(n-1))
}

var compactPool = sync.Pool{
	New: func() any {
		b := make([]byte, MaxSize)
		return &b
	},
}

func (p Page) compact() {
	bp := compactPool.Get().(*[]byte)
	old := Page((*bp)[:len(p)])
	copy(old, p)
	off := len(p)
	for i := range p.Count() {
		c := old.Cell(i)
		off -= len(c)
		copy(p[off:], c)
		le.PutUint16(p.slot(i), uint16(off))
	}
	compactPool.Put(bp)
	le.PutUint16(p[24:], uint16(off))
	le.PutUint16(p[26:], 0)
}

// Seal stores the checksum. The page must not change afterwards.
func (p Page) Seal() { le.PutUint32(p, Checksum(p[4:])) }

// Verify checks that the page is intact and is the one that was asked for.
func (p Page) Verify(id ID) error {
	if le.Uint32(p) != Checksum(p[4:]) {
		return fmt.Errorf("%w: page %d: checksum mismatch", ErrCorrupt, id)
	}
	if p.ID() != id {
		return fmt.Errorf("%w: page %d: found page %d in its place", ErrCorrupt, id, p.ID())
	}
	return nil
}
