// Package epax implements Epistemic PAX (Split-Plane Cognitive Pages), an
// agentic-native storage layout that separates fixed-width columnar epistemic
// metadata (Plane A) and 64-bit semantic/word sketches (Plane B) from
// lazy-hydrated variable-length payloads (Plane C) within each binary page.
package epax

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/sahil0017/aurex/core/page"
)

const (
	Magic          = "EPAX"
	HeaderSize     = 32
	DefaultPageLen = 32768
	DefaultSlots   = 128

	KindFact        uint8 = 1
	KindObservation uint8 = 2
	KindHypothesis  uint8 = 3
	KindInference   uint8 = 4

	StateActive      uint8 = 0
	StateStale       uint8 = 1
	StateDisputed    uint8 = 2
	StateInvalidated uint8 = 3

	flagHasEvidence uint16 = 1 << 6
)

var (
	le         = binary.LittleEndian
	ErrCorrupt = errors.New("epax: corrupt page")
)

// Meta holds the fixed-width epistemic attributes stored in Plane A + Plane B.
type Meta struct {
	SubjectHash uint64
	Confidence  float32
	ValidFrom   int64 // unix nanos (0 = unbounded)
	ValidTo     int64 // unix nanos (0 = unbounded)
	Kind        uint8
	State       uint8
	HasEvidence bool
	TokenCost   uint16
	WordSig     uint64 // 64-bit bloom signature of words/relations
}

// Query specifies Plane A + Plane B filters evaluated before Plane C hydration.
type Query struct {
	SubjectHash     uint64 // 0 = any
	MinConfidence   float32
	ValidAt         int64 // 0 = ignore
	Kind            uint8 // 0 = any
	State           uint8 // matched when FilterState is true
	FilterState     bool
	RequireEvidence bool
	WordSig         uint64 // 0 = ignore; matches when (entry.WordSig & q.WordSig) == q.WordSig
	BudgetTokens    int    // 0 = unlimited
	Limit           int    // 0 = unlimited
}

// Match is a surviving slot whose Plane C payload is lazily sliced.
type Match struct {
	Slot       int
	Confidence float32
	TokenCost  uint16
	Payload    []byte
}

// Page is a binary Epistemic PAX page.
type Page struct {
	buf      []byte
	maxSlots int

	// Precomputed byte offsets of each dense column in Plane A & Plane B.
	offSubj   int
	offConf   int
	offFrom   int
	offTo     int
	offFlags  int
	offTokens int
	offSig    int
	offPOff   int
	offPLen   int
	metaEnd   int
}

// New allocates an empty Epistemic PAX page.
func New(pageID uint64, pageSize, maxSlots int) *Page {
	if pageSize <= 0 {
		pageSize = DefaultPageLen
	}
	if maxSlots <= 0 {
		maxSlots = DefaultSlots
	}
	p := &Page{buf: make([]byte, pageSize), maxSlots: maxSlots}
	copy(p.buf[4:8], Magic)
	le.PutUint32(p.buf[8:12], 0)
	le.PutUint32(p.buf[12:16], uint32(maxSlots))
	le.PutUint64(p.buf[16:24], pageID)
	le.PutUint32(p.buf[24:28], uint32(pageSize))
	p.computeOffsets()
	return p
}

func (p *Page) computeOffsets() {
	n := p.maxSlots
	off := HeaderSize
	p.offSubj = off
	off += n * 8
	p.offConf = off
	off += n * 4
	p.offFrom = off
	off += n * 8
	p.offTo = off
	off += n * 8
	p.offFlags = off
	off += n * 2
	p.offTokens = off
	off += n * 2
	p.offSig = off
	off += n * 8
	p.offPOff = off
	off += n * 4
	p.offPLen = off
	off += n * 2
	p.metaEnd = off
}

func (p *Page) Count() int { return int(le.Uint32(p.buf[8:12])) }

func (p *Page) payloadCursor() int { return int(le.Uint32(p.buf[24:28])) }

func packFlags(kind, state uint8, hasEv bool) uint16 {
	f := uint16(kind&0x7) | (uint16(state&0x7) << 3)
	if hasEv {
		f |= flagHasEvidence
	}
	return f
}

// Append writes a claim's columnar metadata into Plane A/B and its raw payload
// into Plane C. Returns false if the page does not have enough room.
func (p *Page) Append(m Meta, payload []byte) bool {
	cnt := p.Count()
	if cnt >= p.maxSlots {
		return false
	}
	cur := p.payloadCursor()
	if cur-len(payload) < p.metaEnd {
		return false
	}
	newCur := cur - len(payload)
	copy(p.buf[newCur:cur], payload)

	le.PutUint64(p.buf[p.offSubj+cnt*8:], m.SubjectHash)
	le.PutUint32(p.buf[p.offConf+cnt*4:], math.Float32bits(m.Confidence))
	le.PutUint64(p.buf[p.offFrom+cnt*8:], uint64(m.ValidFrom))
	le.PutUint64(p.buf[p.offTo+cnt*8:], uint64(m.ValidTo))
	le.PutUint16(p.buf[p.offFlags+cnt*2:], packFlags(m.Kind, m.State, m.HasEvidence))
	le.PutUint16(p.buf[p.offTokens+cnt*2:], m.TokenCost)
	le.PutUint64(p.buf[p.offSig+cnt*8:], m.WordSig)
	le.PutUint32(p.buf[p.offPOff+cnt*4:], uint32(newCur))
	le.PutUint16(p.buf[p.offPLen+cnt*2:], uint16(len(payload)))

	le.PutUint32(p.buf[8:12], uint32(cnt+1))
	le.PutUint32(p.buf[24:28], uint32(newCur))
	return true
}

// UpdateEpistemic mutates a claim's confidence and state directly in Plane A
// in O(1) without touching or re-serializing its Plane C payload.
func (p *Page) UpdateEpistemic(slot int, confidence float32, state uint8) {
	le.PutUint32(p.buf[p.offConf+slot*4:], math.Float32bits(confidence))
	f := le.Uint16(p.buf[p.offFlags+slot*2:])
	f = (f &^ (0x7 << 3)) | (uint16(state&0x7) << 3)
	le.PutUint16(p.buf[p.offFlags+slot*2:], f)
}

// ScanFilter evaluates Plane A + Plane B predicates sequentially across dense
// columnar arrays and only slices Plane C payloads for surviving matches.
// Returns updated usedTokens and whether Budget/Limit was reached.
func (p *Page) ScanFilter(q Query, usedTokens int, out []Match) ([]Match, int, bool) {
	cnt := p.Count()
	buf := p.buf
	for i := range cnt {
		// 1. Flags check (Kind, State, Evidence) — 2-byte dense array.
		flags := le.Uint16(buf[p.offFlags+i*2:])
		if q.FilterState && uint8((flags>>3)&0x7) != q.State {
			continue
		}
		if q.Kind != 0 && uint8(flags&0x7) != q.Kind {
			continue
		}
		if q.RequireEvidence && flags&flagHasEvidence == 0 {
			continue
		}

		// 2. Confidence gate — 4-byte dense array.
		conf := math.Float32frombits(le.Uint32(buf[p.offConf+i*4:]))
		if conf < q.MinConfidence {
			continue
		}

		// 3. Subject hash gate.
		if q.SubjectHash != 0 && le.Uint64(buf[p.offSubj+i*8:]) != q.SubjectHash {
			continue
		}

		// 4. Temporal validity gate.
		if q.ValidAt != 0 {
			vf := int64(le.Uint64(buf[p.offFrom+i*8:]))
			vt := int64(le.Uint64(buf[p.offTo+i*8:]))
			if (vf != 0 && q.ValidAt < vf) || (vt != 0 && q.ValidAt > vt) {
				continue
			}
		}

		// 5. Plane B 64-bit word/relation sketch gate (single bitwise AND!).
		if q.WordSig != 0 && (le.Uint64(buf[p.offSig+i*8:])&q.WordSig) != q.WordSig {
			continue
		}

		// 6. Token budget gate BEFORE touching Plane C payload!
		toks := le.Uint16(buf[p.offTokens+i*2:])
		if q.BudgetTokens > 0 && usedTokens+int(toks) > q.BudgetTokens {
			return out, usedTokens, true
		}

		// 7. Only surviving matches touch Plane C.
		poff := int(le.Uint32(buf[p.offPOff+i*4:]))
		plen := int(le.Uint16(buf[p.offPLen+i*2:]))
		usedTokens += int(toks)
		out = append(out, Match{
			Slot:       i,
			Confidence: conf,
			TokenCost:  toks,
			Payload:    buf[poff : poff+plen],
		})
		if q.Limit > 0 && len(out) >= q.Limit {
			return out, usedTokens, true
		}
	}
	return out, usedTokens, false
}

func (p *Page) Seal() {
	le.PutUint32(p.buf[0:4], page.Checksum(p.buf[4:]))
}

func (p *Page) Verify() error {
	if string(p.buf[4:8]) != Magic {
		return fmt.Errorf("%w: bad magic", ErrCorrupt)
	}
	if le.Uint32(p.buf[0:4]) != page.Checksum(p.buf[4:]) {
		return fmt.Errorf("%w: checksum mismatch", ErrCorrupt)
	}
	return nil
}

// Hash64 computes FNV-1a 64-bit hash for subject/word signatures.
func Hash64(s string) uint64 {
	var h uint64 = 14695981039346656037
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		h ^= uint64(c)
		h *= 1099511628211
	}
	return h
}

// WordSignature builds a 64-bit Bloom signature (2 bits per word) over text.
func WordSignature(text string) uint64 {
	var sig uint64
	for _, w := range strings.Fields(text) {
		h := Hash64(w)
		sig |= 1 << (h & 63)
		sig |= 1 << ((h >> 17) & 63)
	}
	return sig
}
