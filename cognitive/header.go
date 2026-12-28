package cognitive

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// Every version of a claim has a header: a short binary summary, stored apart from
// the text under the same key. Most claims can be ruled out, ranked and counted
// from headers alone, so RECALL reads only the claims it is likely to return.
//
// A header holds only what never changes once a version is written. A claim's state
// and final confidence depend on the time, the branch, its premises and its
// source's record, so storing them would let them go out of date. The header gives
// an upper limit on confidence instead.

type header struct {
	rev, seq    uint64
	text        uint64 // see Version.text
	at          time.Time
	kind        string
	conf        float64
	source      string
	from, until *time.Time
	tokens      int // size in a prompt, not counting any reason for its state
	outcome     byte
	invalid     bool
	evidence    bool
	rests       bool // on claims or records
	rewritten   bool // some branch has other content, so the word index is not exact
}

// Format 1 lacked the text number. Format 3 is shorter: it stores confidence with
// appendShare, how much older the text is, and sources that are agents without "agent:".
const headerFormat = 3

const (
	hInvalid = 1 << iota
	hEvidence
	hRests
	hFrom
	hUntil
	hAgent
)

const (
	unchecked byte = iota
	confirmed
	refuted
)

var kinds = []string{Fact, Observation, Hypothesis, Inference, Decision}

func (v *Version) header() ([]byte, error) {
	kind := slices.Index(kinds, v.Kind)
	if kind < 0 {
		return nil, fmt.Errorf("claim %s has unknown kind %q", v.ID, v.Kind)
	}
	var flags, outcome byte
	set := func(on bool, f byte) {
		if on {
			flags |= f
		}
	}
	set(v.Invalid, hInvalid)
	set(len(v.Evidence) > 0, hEvidence)
	set(len(v.Premises)+len(v.Records) > 0, hRests)
	set(v.From != nil, hFrom)
	set(v.Until != nil, hUntil)
	switch v.Outcome {
	case "confirmed":
		outcome = confirmed
	case "refuted":
		outcome = refuted
	}
	b := append(make([]byte, 0, 48), headerFormat, flags, byte(kind), outcome)
	source, agent := strings.CutPrefix(v.Source, AgentSource(""))
	if agent {
		b[1] |= hAgent
	}
	b = appendShare(b, v.Conf)
	b = binary.AppendUvarint(b, v.Rev)
	b = binary.AppendUvarint(b, uint64(EstimateTokens(&Assessment{Version: v})))
	b = binary.AppendUvarint(b, v.Rev-v.text())
	b = appendTime(b, v.At)
	for _, t := range []*time.Time{v.From, v.Until} {
		if t != nil {
			b = appendTime(b, *t)
		}
	}
	return append(b, source...), nil
}

// Seconds and nanoseconds are kept apart to cover every year.
func appendTime(b []byte, t time.Time) []byte {
	return binary.AppendUvarint(binary.AppendVarint(b, t.Unix()), uint64(t.Nanosecond()))
}

func parseHeader(b []byte) (*header, error) {
	if len(b) < 5 || b[0] < 3 && len(b) < 12 || b[0] == 0 || b[0] > headerFormat || int(b[2]) >= len(kinds) || b[3] > refuted {
		return nil, fmt.Errorf("%w: claim header", engine.ErrCorrupt)
	}
	format, flags := b[0], b[1]
	h := &header{
		kind: kinds[b[2]], outcome: b[3],
		invalid: flags&hInvalid != 0, evidence: flags&hEvidence != 0, rests: flags&hRests != 0,
	}
	bad := false
	if b = b[4:]; format >= 3 {
		r := &reader{b: b}
		h.conf = r.share()
		b, bad = r.b, r.bad
	} else {
		h.conf = math.Float64frombits(binary.LittleEndian.Uint64(b))
		b = b[8:]
	}
	number := func() uint64 {
		x, n := binary.Uvarint(b)
		if n <= 0 {
			bad = true
			return 0
		}
		b = b[n:]
		return x
	}
	moment := func() time.Time {
		s, n := binary.Varint(b)
		if n <= 0 {
			bad = true
			return time.Time{}
		}
		b = b[n:]
		return time.Unix(s, int64(number())).UTC()
	}
	h.rev, h.tokens = number(), int(number())
	h.text = h.rev
	if format == 2 {
		h.text = number()
	} else if format >= 3 {
		h.text -= number()
	}
	h.at = moment()
	if flags&hFrom != 0 {
		t := moment()
		h.from = &t
	}
	if flags&hUntil != 0 {
		t := moment()
		h.until = &t
	}
	if bad {
		return nil, fmt.Errorf("%w: claim header", engine.ErrCorrupt)
	}
	h.source = string(b)
	if flags&hAgent != 0 {
		h.source = AgentSource(h.source)
	}
	return h, nil
}

func putHeader(tx *engine.Tx, v *Version) error {
	b, err := v.header()
	if err != nil {
		return err
	}
	return kv.PutLater(tx, kv.Headers, kv.StoreKey(v.ID, v.Branch, v.Seq), b)
}

// renumber moves the claims of a database made by an earlier version to where they are kept
// now, in the present form. That version may not have had headers or a binary form.
func renumber(tx *engine.Tx) error {
	if _, err := tx.Collection(kv.OldClaims); errors.Is(err, engine.ErrNoCollection) {
		return nil
	} else if err != nil {
		return err
	}
	err := kv.Scan(tx, kv.OldClaims, "", func(_ string, v Version) error {
		if err := kv.PutLater(tx, kv.BySubject, kv.SubjectKey(v.Subject, v.Attribute, v.ID), nil); err != nil {
			return err
		}
		b, err := v.MarshalBinary()
		if err != nil {
			return err
		}
		if err := kv.PutLater(tx, kv.Claims, kv.StoreKey(v.ID, v.Branch, v.Seq), b); err != nil {
			return err
		}
		return putHeader(tx, &v)
	})
	if err != nil {
		return err
	}
	for _, name := range []string{kv.OldClaims, kv.OldHeaders, kv.OldBySubject} {
		if err := tx.DropCollection(name); err != nil && !errors.Is(err, engine.ErrNoCollection) {
			return err
		}
	}
	return nil
}

// headers visits the current header of each visible claim whose key starts with
// prefix, in order of id.
func (v *View) headers(prefix string, fn func(id string, h *header)) error {
	var id string
	var best *header
	var rev uint64
	mixed := false
	flush := func() {
		if best != nil {
			best.rewritten = mixed
			fn(id, best)
		}
	}
	err := kv.ScanKeys(v.tx, kv.Headers, prefix, func(k, b []byte) error {
		this, branch, seq, err := kv.ParseStoreKey(k)
		if err != nil {
			return err
		}
		h, err := parseHeader(b)
		if err != nil {
			return err
		}
		h.seq = seq
		if this != id {
			flush()
			id, best, rev, mixed = this, nil, h.rev, false
		}
		mixed = mixed || h.rev != rev
		for _, c := range v.chain {
			if branch == c.branch && h.seq <= c.seq && (v.known == nil || !h.at.After(*v.known)) &&
				(best == nil || h.seq > best.seq) {
				best = h
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	flush()
	return nil
}

// head returns the header of a claim's current version, or nil.
func (v *View) head(id string) (*header, error) {
	if h, ok := v.heads[id]; ok || v.allHeads {
		return h, nil
	}
	var out *header
	err := v.headers(kv.ClaimKey(id), func(_ string, h *header) { out = h })
	if err == nil {
		keep(&v.heads, id, out)
	}
	return out, err
}

// loadHeads reads every header, unless looking up n of them would cost less.
func (v *View) loadHeads(n int) error {
	if v.allHeads || n == 0 {
		return nil
	}
	if n > 0 {
		// The stamp is at least the number of versions. A lookup costs about as
		// much as reading 16 headers in order.
		s, _, err := kv.Get[kv.Stamp](v.tx, kv.Meta, "stamp")
		if err != nil || uint64(n)*16 < s.Seq {
			return err
		}
	}
	err := v.headers("", func(id string, h *header) { keep(&v.heads, id, h) })
	v.allHeads = err == nil
	return err
}

// reliance says how far a claim can be relied on, ignoring contradictions.
func (v *View) reliance(id string, h *header) (string, error) {
	switch {
	case h.invalid:
		return Invalidated, nil
	case h.from != nil && v.now.Before(*h.from):
		return Pending, nil
	case h.until != nil && !v.now.Before(*h.until):
		return Expired, nil
	case !h.rests:
		return Active, nil
	}
	s, _, err := v.standing(id)
	return s, err
}

// possible reports whether a claim with this header, and at most this confidence,
// could meet a condition.
func possible(e aql.Expr, h *header, most float64) bool {
	if a, ok := e.(aql.And); ok {
		return possible(a.L, h, most) && possible(a.R, h, most)
	}
	if c, ok := e.(*aql.Comparison); ok && c.Field == "confidence" && (c.Op == ">" || c.Op == ">=") {
		return c.Eval(func(string) aql.Value { return aql.Value{V: most} }) == aql.True
	}
	known := true
	_ = e.Walk(func(c *aql.Comparison) error {
		known = known && (c.Field == "kind" || c.Field == "source")
		return nil
	})
	return !known || e.Eval(func(f string) aql.Value {
		if f == "kind" {
			return aql.Value{V: h.kind}
		}
		return aql.Value{V: h.source}
	}) == aql.True
}
