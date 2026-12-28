package cognitive

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// A version is stored as a format byte, flags, and its fields in a fixed order.
// Numbers are varints, and texts and lists start with their length. Versions used
// to be stored as JSON objects, which package kv still reads.
//
// Format 2 leaves out what is usual: a claim is mostly on main, from the agent that
// wrote it, without remarks, and numbered after its first version. Format 1 is
// still read.
const versionFormat = 2

const (
	vMany = 1 << iota
	vInvalid
	vFrom
	vUntil
	vNumbered // the id is a number, stored as its distance from Seq
	vMain     // the branch is main
	vOwn      // the source is the agent
	vRemarks  // there is a note, reason or outcome
)

// Texts that are common in a field are stored as their position here, plus one.
// Others follow a zero. Only add to the end.
var ops = []string{"remember", "decide", "revise", "confirm", "validate", "invalidate", "merge"}

func appendOneOf(b []byte, known []string, s string) []byte {
	if i := slices.Index(known, s); i >= 0 {
		return append(b, byte(i+1))
	}
	return appendText(append(b, 0), s)
}

func (r *reader) oneOf(known []string) string {
	i := int(r.byte())
	if i == 0 {
		return r.text()
	}
	if i > len(known) {
		r.bad = true
		return ""
	}
	return known[i-1]
}

// appendShare writes a number such as 0.95 in two bytes if it has at most three
// decimals, and in nine otherwise.
func appendShare(b []byte, x float64) []byte {
	if x >= 0 && x <= 1 && !math.Signbit(x) {
		if n := math.Round(x * 1000); n/1000 == x {
			return binary.AppendUvarint(b, uint64(n)+1)
		}
	}
	return binary.LittleEndian.AppendUint64(append(b, 0), math.Float64bits(x))
}

func (r *reader) share() float64 {
	n := r.uint()
	if n == 0 {
		return r.float()
	}
	if n > 1001 {
		r.bad = true
	}
	return float64(n-1) / 1000
}

const (
	tagNull byte = iota
	tagInt
	tagFloat
	tagFalse
	tagTrue
	tagText
	tagKey // of a record whose primary key has several fields
)

func appendText(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

func appendValue(b []byte, v aql.Value) []byte {
	switch x := v.V.(type) {
	case int64:
		return binary.AppendVarint(append(b, tagInt), x)
	case float64:
		return binary.LittleEndian.AppendUint64(append(b, tagFloat), math.Float64bits(x))
	case bool:
		if x {
			return append(b, tagTrue)
		}
		return append(b, tagFalse)
	case string:
		return appendText(append(b, tagText), x)
	case aql.Key:
		return appendText(append(b, tagKey), string(x))
	}
	return append(b, tagNull)
}

func (v *Version) MarshalBinary() ([]byte, error) {
	var flags byte
	if v.Many {
		flags |= vMany
	}
	if v.Invalid {
		flags |= vInvalid
	}
	if v.From != nil {
		flags |= vFrom
	}
	if v.Until != nil {
		flags |= vUntil
	}
	id, numbered := kv.ClaimNumber(v.ID)
	if numbered {
		flags |= vNumbered
	}
	if v.Branch == Main {
		flags |= vMain
	}
	if v.Source == AgentSource(v.Agent) {
		flags |= vOwn
	}
	if v.Note != "" || v.Reason != "" || v.Outcome != "" {
		flags |= vRemarks
	}
	b := append(make([]byte, 0, 160), versionFormat, flags)
	b = binary.AppendUvarint(b, v.Seq)
	b = binary.AppendUvarint(b, v.Seq-v.Rev)
	b = binary.AppendUvarint(b, v.Text)
	b = appendTime(b, v.At)
	if v.From != nil {
		b = appendTime(b, *v.From)
	}
	if v.Until != nil {
		b = appendTime(b, *v.Until)
	}
	b = appendShare(b, v.Conf)
	b = appendValue(b, v.Value)
	if numbered {
		b = binary.AppendUvarint(b, v.Seq-id)
	} else {
		b = appendText(b, v.ID)
	}
	if v.Branch != Main {
		b = appendText(b, v.Branch)
	}
	b = appendOneOf(b, ops, v.Op)
	b = appendOneOf(b, kinds, v.Kind)
	b = appendText(b, v.Agent)
	if flags&vOwn == 0 {
		b = appendText(b, v.Source)
	}
	b = appendText(appendText(b, v.Subject), v.Attribute)
	if flags&vRemarks != 0 {
		b = appendText(appendText(appendText(b, v.Note), v.Reason), v.Outcome)
	}
	b = binary.AppendUvarint(b, uint64(len(v.Evidence)))
	for _, s := range v.Evidence {
		b = appendText(b, s)
	}
	b = binary.AppendUvarint(b, uint64(len(v.Premises)))
	for _, p := range v.Premises {
		b = binary.AppendUvarint(appendText(b, p.ID), p.Rev)
	}
	b = binary.AppendUvarint(b, uint64(len(v.Records)))
	for _, p := range v.Records {
		b = appendText(appendValue(appendText(b, p.Collection), p.Key), p.Rev)
	}
	return b, nil
}

// texts are the text fields in the order of format 1.
func (v *Version) texts() [11]*string {
	return [...]*string{&v.ID, &v.Branch, &v.Op, &v.Agent, &v.Subject, &v.Attribute, &v.Kind, &v.Source, &v.Note, &v.Reason, &v.Outcome}
}

var errVersion = errors.New("malformed claim")

// reader takes values from the front of b. After a mistake it returns zeros.
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) take(n uint64) []byte {
	if n > uint64(len(r.b)) {
		r.bad, r.b = true, nil
		return nil
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *reader) byte() byte {
	if b := r.take(1); b != nil {
		return b[0]
	}
	return 0
}

func (r *reader) uint() uint64 {
	x, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.bad, r.b = true, nil
		return 0
	}
	r.b = r.b[n:]
	return x
}

func (r *reader) int() int64 {
	x, n := binary.Varint(r.b)
	if n <= 0 {
		r.bad, r.b = true, nil
		return 0
	}
	r.b = r.b[n:]
	return x
}

func (r *reader) float() float64 {
	if b := r.take(8); b != nil {
		return math.Float64frombits(binary.LittleEndian.Uint64(b))
	}
	return 0
}

func (r *reader) text() string { return string(r.take(r.uint())) }

func (r *reader) time() time.Time {
	s := r.int()
	return time.Unix(s, int64(r.uint())).UTC()
}

// size reads the length of a list whose items take at least one byte each.
func (r *reader) size() int {
	n := r.uint()
	if n > uint64(len(r.b)) {
		r.bad, r.b = true, nil
		return 0
	}
	return int(n)
}

func (r *reader) value() aql.Value {
	switch r.byte() {
	case tagNull:
		return aql.Value{}
	case tagInt:
		return aql.Value{V: r.int()}
	case tagFloat:
		return aql.Value{V: r.float()}
	case tagFalse:
		return aql.Value{V: false}
	case tagTrue:
		return aql.Value{V: true}
	case tagText:
		return aql.Value{V: r.text()}
	case tagKey:
		return aql.Value{V: aql.Key(r.text())}
	}
	r.bad = true
	return aql.Value{}
}

func (v *Version) UnmarshalBinary(b []byte) error {
	r := &reader{b: b}
	format := r.byte()
	if format == 0 || format > versionFormat {
		return errVersion
	}
	flags := r.byte()
	*v = Version{Many: flags&vMany != 0, Invalid: flags&vInvalid != 0}
	v.Seq, v.Rev, v.Text = r.uint(), r.uint(), r.uint()
	if format >= 2 {
		v.Rev = v.Seq - v.Rev
	}
	v.At = r.time()
	if flags&vFrom != 0 {
		t := r.time()
		v.From = &t
	}
	if flags&vUntil != 0 {
		t := r.time()
		v.Until = &t
	}
	if format == 1 {
		v.Conf = r.float()
		v.Value = r.value()
		for _, s := range v.texts() {
			*s = r.text()
		}
	} else {
		v.Conf = r.share()
		v.Value = r.value()
		if flags&vNumbered != 0 {
			v.ID = kv.ClaimID(v.Seq - r.uint())
		} else {
			v.ID = r.text()
		}
		if v.Branch = Main; flags&vMain == 0 {
			v.Branch = r.text()
		}
		v.Op, v.Kind, v.Agent = r.oneOf(ops), r.oneOf(kinds), r.text()
		if flags&vOwn != 0 {
			v.Source = AgentSource(v.Agent)
		} else {
			v.Source = r.text()
		}
		v.Subject, v.Attribute = r.text(), r.text()
		if flags&vRemarks != 0 {
			v.Note, v.Reason, v.Outcome = r.text(), r.text(), r.text()
		}
	}
	for range r.size() {
		v.Evidence = append(v.Evidence, r.text())
	}
	for range r.size() {
		v.Premises = append(v.Premises, Premise{r.text(), r.uint()})
	}
	for range r.size() {
		v.Records = append(v.Records, RecordPremise{r.text(), r.value(), r.text()})
	}
	if r.bad || len(r.b) != 0 {
		return errVersion
	}
	return nil
}
