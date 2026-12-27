// Package cognitive stores what agents know: versioned claims with evidence,
// derivations and validity, on branches that can be merged.
//
// Whether a claim can still be relied on is never stored. It is worked out when
// read, from the current state of everything the claim rests on, so it cannot be
// out of date and is correct on every branch and at every past moment.
package cognitive

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

const (
	Fact        = "fact"
	Observation = "observation"
	Hypothesis  = "hypothesis"
	Inference   = "inference"
	Decision    = "decision"
)

// Used when no confidence is given, so that omission never means certainty.
var defaultConfidence = map[string]float64{Fact: 0.95, Observation: 0.8, Inference: 0.6, Hypothesis: 0.3, Decision: 1}

// Premise is a claim relied on, and which content of it was relied on.
type Premise struct {
	ID  string
	Rev uint64
}

// RecordPremise is a record relied on, and which content of it was relied on.
type RecordPremise struct {
	Collection string
	Key        aql.Value
	Rev        string
}

func (p RecordPremise) ref() aql.RecordRef {
	return aql.RecordRef{Collection: p.Collection, Key: p.Key}
}
func (p RecordPremise) String() string { return p.ref().String() }

// Version is one state of a claim on one branch.
type Version struct {
	ID        string
	Branch    string
	Seq       uint64 // when this version was written to this branch
	Rev       uint64 // changes only when content does; kept by confirming and merging
	Text      uint64 `json:",omitempty"` // Rev when the text was written, if not this one
	At        time.Time
	Op        string
	Agent     string
	Subject   string
	Attribute string
	Many      bool `json:",omitempty"`
	Value     aql.Value
	Kind      string
	Conf      float64
	Source    string
	Evidence  []string        `json:",omitempty"`
	From      *time.Time      `json:",omitempty"`
	Until     *time.Time      `json:",omitempty"`
	Premises  []Premise       `json:",omitempty"`
	Records   []RecordPremise `json:",omitempty"`
	Note      string          `json:",omitempty"`
	Reason    string          `json:",omitempty"`
	Invalid   bool            `json:",omitempty"`
	Outcome   string          `json:",omitempty"` // "confirmed", "refuted" or ""
}

// text identifies the wording, which embeddings belong to.
func (v *Version) text() uint64 {
	if v.Text != 0 {
		return v.Text
	}
	return v.Rev
}

// String renders the assertion.
func (v *Version) String() string {
	if v.Kind == Decision {
		return "DECISION " + v.Value.String()
	}
	op := "="
	if v.Many {
		op = "HAS"
	}
	return aql.Name(v.Subject) + "." + aql.Name(v.Attribute) + " " + op + " " + v.Value.String()
}

type origin struct {
	Branch string
	Seq    uint64
}

// The sequence number, then the branch. Origins used to be stored as JSON.
func (o origin) MarshalBinary() ([]byte, error) {
	return append(binary.AppendUvarint([]byte{1}, o.Seq), o.Branch...), nil
}

func (o *origin) UnmarshalBinary(b []byte) error {
	seq, n := binary.Uvarint(b[1:])
	if b[0] != 1 || n <= 0 {
		return errors.New("malformed origin")
	}
	*o = origin{string(b[1+n:]), seq}
	return nil
}

// getVersion reads one version, whose key may have been written by an earlier AUREX.
func getVersion(tx *engine.Tx, id, branch string, seq uint64) (Version, bool, error) {
	v, ok, err := kv.Get[Version](tx, kv.Claims, kv.VersionKey(id, branch, seq))
	if ok || err != nil {
		return v, ok, err
	}
	return kv.Get[Version](tx, kv.Claims, kv.Key(id, branch, kv.Seq(seq)))
}

// Writer changes knowledge on one branch as one agent.
type Writer struct {
	*View
	Agent string
	stamp *kv.Stamp
}

// NewWriter returns a writer for an open branch.
func NewWriter(tx *engine.Tx, branch, agent string, now time.Time) (*Writer, error) {
	b, err := GetBranch(tx, branch)
	if err != nil {
		return nil, err
	}
	if b.State != Open {
		return nil, fmt.Errorf("branch %s is %s", aql.Name(branch), b.State)
	}
	v, err := NewView(tx, branch, now)
	return &Writer{View: v, Agent: agent}, err
}

// next returns the stamp shared by everything one statement writes.
func (w *Writer) next() (kv.Stamp, error) {
	if w.stamp == nil {
		s, err := kv.Next(w.tx, w.now)
		if err != nil {
			return s, err
		}
		w.stamp = &s
	}
	return *w.stamp, nil
}

// write stores a new version and its index entries. fresh means the claim is new.
func (w *Writer) write(v *Version, fresh bool) error {
	s, err := w.next()
	if err != nil {
		return err
	}
	v.Branch, v.Seq, v.At = w.branch, s.Seq, s.At
	if v.Rev == 0 { // otherwise this content has been written, and indexed, before
		v.Rev, v.Text = s.Seq, 0
		if !fresh {
			if old, err := w.find(v.ID); err != nil {
				return err
			} else if old != nil && old.searchable() == v.searchable() {
				v.Text = old.text()
			}
		}
		if err := indexWords(w.tx, v); err != nil {
			return err
		}
	}
	b, err := v.MarshalBinary()
	if err != nil {
		return err
	}
	key := kv.VersionKey(v.ID, v.Branch, v.Seq)
	if err := kv.PutLater(w.tx, kv.Claims, key, b); err != nil {
		return err
	}
	h, err := v.header()
	if err != nil {
		return err
	}
	if err := kv.PutLater(w.tx, kv.Headers, key, h); err != nil {
		return err
	}
	// Not later, because every statement reads what is known about its subject.
	if err := kv.PutBytes(w.tx, kv.BySubject, kv.Key(v.Subject, v.Attribute, v.ID), nil); err != nil {
		return err
	}
	list := func(coll string, key ...string) {
		if err == nil {
			err = kv.List(w.tx, coll, kv.Key(key...))
		}
	}
	if err == nil {
		err = kv.Add(w.tx, kv.ByBranch, kv.Key(v.Branch, ""), v.ID)
	}
	for _, p := range v.Premises {
		list(kv.Dependents, p.ID, v.ID)
	}
	for _, p := range v.Records {
		list(kv.Dependents, p.String(), v.ID)
	}
	if v.Outcome != "" {
		list(kv.Outcomes, v.Source, v.ID)
	}
	if err != nil {
		return err
	}
	if v.Text == 0 && v.Rev == v.Seq {
		if err := w.awaitEmbedding(v); err != nil {
			return err
		}
	}
	w.reset()
	now := *v // v may be changed and written again
	keep(&w.cache, v.ID, &now)
	return nil
}

// premises pins the current content of the given claims.
func (w *Writer) premises(ids []string) ([]Premise, error) {
	var out []Premise
	for _, id := range ids {
		a, err := w.Assess(id)
		if err != nil {
			return nil, err
		}
		if a.State != Active && a.State != Disputed {
			return nil, fmt.Errorf("cannot rely on %s: it is %s (%s)", id, a.State, a.Because)
		}
		if !slices.ContainsFunc(out, func(p Premise) bool { return p.ID == id }) {
			out = append(out, Premise{id, a.Rev})
		}
	}
	return out, nil
}

// records pins the current content of the given records.
func (w *Writer) records(refs []aql.RecordRef) ([]RecordPremise, error) {
	var out []RecordPremise
	for _, r := range refs {
		full, _, rev, ok, err := record.Get(w.tx, w.branch, r)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("cannot rely on %s: there is no such record", full)
		}
		p := RecordPremise{full.Collection, full.Key, rev}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// repin pins a version's records again as they are now.
func (w *Writer) repin(v *Version) (err error) {
	var refs []aql.RecordRef
	for _, p := range v.Records {
		refs = append(refs, p.ref())
	}
	v.Records, err = w.records(refs)
	return err
}

// admit enforces the rules that keep kinds of knowledge apart.
func (w *Writer) admit(v *Version) error {
	if v.From != nil && v.Until != nil && !v.From.Before(*v.Until) {
		return errors.New("VALID FROM must be before VALID UNTIL")
	}
	switch v.Kind {
	case Inference:
		if len(v.Premises)+len(v.Records) == 0 {
			return errors.New("an inference must say what it is DERIVED FROM")
		}
	case Fact:
		if len(v.Evidence) == 0 {
			return errors.New("a fact needs EVIDENCE; without it, record an observation")
		}
		for _, p := range v.Premises {
			c, err := w.Current(p.ID)
			if err != nil {
				return err
			}
			if c.Kind != Fact && c.Kind != Observation {
				return fmt.Errorf("a fact cannot rest on %s, which is only a %s", p.ID, c.Kind)
			}
		}
	}
	return nil
}

func (w *Writer) create(v *Version) error {
	if err := w.admit(v); err != nil {
		return err
	}
	s, err := w.next()
	if err != nil {
		return err
	}
	name, err := kv.Name(w.tx, s)
	if err != nil {
		return err
	}
	v.ID, v.Agent = kv.ClaimID(name), w.Agent
	b, _ := origin{w.branch, s.Seq}.MarshalBinary()
	if err := kv.PutLater(w.tx, kv.Origins, v.ID, b); err != nil {
		return err
	}
	return w.write(v, true)
}

// AgentSource is the source of a claim that names none.
func AgentSource(agent string) string { return "agent:" + agent }

func (w *Writer) Remember(s aql.Remember) (*Assessment, error) {
	v := &Version{
		Op: "remember", Subject: s.Subject, Attribute: s.Attribute, Many: s.Many, Value: s.Value,
		Kind: Observation, Source: AgentSource(w.Agent),
	}
	if len(s.Premises)+len(s.Records) > 0 {
		v.Kind = Inference
	}
	if err := w.apply(v, s.Details); err != nil {
		return nil, err
	}
	if s.Confidence == nil {
		v.Conf = defaultConfidence[v.Kind]
	}
	if err := w.create(v); err != nil {
		return nil, err
	}
	if err := w.embed(v, s.Embedding); err != nil {
		return nil, err
	}
	return w.Assess(v.ID)
}

func (w *Writer) Decide(s aql.Decide) (*Assessment, error) {
	ps, err := w.premises(s.Premises)
	if err != nil {
		return nil, err
	}
	rs, err := w.records(s.Records)
	if err != nil {
		return nil, err
	}
	v := &Version{
		Op: "decide", Subject: "decision", Attribute: "made", Many: true, Value: aql.Value{V: s.Title},
		Kind: Decision, Conf: 1, Source: AgentSource(w.Agent), Premises: ps, Records: rs,
	}
	if s.Note != nil {
		v.Note = *s.Note
	}
	if err := w.create(v); err != nil {
		return nil, err
	}
	return w.Assess(v.ID)
}

// apply copies the clauses that were given.
func (w *Writer) apply(v *Version, d aql.Details) error {
	if d.Kind != "" {
		v.Kind = d.Kind
	}
	if d.Confidence != nil {
		v.Conf = *d.Confidence
	}
	if d.Source != nil {
		v.Source = *d.Source
	}
	if d.Evidence != nil {
		v.Evidence = d.Evidence
	}
	if d.From != nil {
		v.From = d.From
	}
	if d.Until != nil {
		v.Until = d.Until
	}
	if d.Note != nil {
		v.Note = *d.Note
	}
	if d.Premises != nil {
		ps, err := w.premises(d.Premises)
		if err != nil {
			return err
		}
		v.Premises = ps
		if v.Records, err = w.records(d.Records); err != nil {
			return err
		}
	}
	return nil
}

// edit returns a copy of a claim's current version to be written as the next.
func (w *Writer) edit(id, op, reason string) (*Version, error) {
	c, err := w.Current(id)
	if err != nil {
		return nil, err
	}
	if c.Invalid {
		return nil, fmt.Errorf("%s is invalidated; make a new claim instead", id)
	}
	v := *c
	v.Op, v.Reason, v.Agent = op, reason, w.Agent
	return &v, nil
}

// Revise changes a claim's content, which makes everything resting on it stale.
func (w *Writer) Revise(s aql.Revise) (*Assessment, error) {
	v, err := w.edit(s.ID, "revise", s.Reason)
	if err != nil {
		return nil, err
	}
	if v.Kind == Decision {
		return nil, fmt.Errorf("%s is a decision; INVALIDATE it and DECIDE again so the record stays intact", s.ID)
	}
	if err := w.apply(v, s.Details); err != nil {
		return nil, err
	}
	if s.Value != nil {
		v.Value = *s.Value
	}
	if s.Premises == nil && len(v.Premises) > 0 {
		// The author is restating the claim now, so it must hold now.
		var ids []string
		for _, p := range v.Premises {
			ids = append(ids, p.ID)
		}
		if v.Premises, err = w.premises(ids); err != nil {
			return nil, fmt.Errorf("%w; give new premises with DERIVED FROM", err)
		}
	}
	if s.Premises == nil {
		if err := w.repin(v); err != nil {
			return nil, fmt.Errorf("%w; give new premises with DERIVED FROM", err)
		}
	}
	for _, p := range v.Premises {
		if rests, err := w.restsOn(p.ID, v.ID, map[string]bool{}); err != nil {
			return nil, err
		} else if rests {
			return nil, fmt.Errorf("%s already rests on %s, so the reasoning would be circular", p.ID, v.ID)
		}
	}
	if err := w.admit(v); err != nil {
		return nil, err
	}
	v.Rev, v.Outcome = 0, ""
	if err := w.write(v, false); err != nil {
		return nil, err
	}
	if s.Embedding != nil && v.Text != 0 {
		// The text is shared with earlier versions, perhaps on other branches, whose
		// embedding must not change with this one.
		v.Text = 0
		if err := w.rewrite(v); err != nil { // no need to wait for one, as it is given
			return nil, err
		}
	}
	if err := w.embed(v, s.Embedding); err != nil {
		return nil, err
	}
	return w.Assess(v.ID)
}

// rewrite replaces the version this statement has just written.
func (w *Writer) rewrite(v *Version) error {
	if err := kv.Put(w.tx, kv.Claims, kv.VersionKey(v.ID, v.Branch, v.Seq), v); err != nil {
		return err
	}
	w.reset()
	return putHeader(w.tx, v)
}

// embed stores the embedding of a version this statement has just written.
func (w *Writer) embed(v *Version, e []float32) error {
	if e == nil {
		return nil
	}
	s, err := w.next()
	if err != nil {
		return err
	}
	if err := w.embeddedOtherwise(v); err != nil {
		return err
	}
	return router.PutVector(w.tx, s.Seq, v.ID, v.text(), e)
}

// Embed gives a claim's present text an embedding. The claim itself is unchanged,
// so nothing that rests on it becomes stale. Text is shared between branches, so
// this can affect others unless the text was written on this one; own requires that.
func (w *Writer) Embed(id string, e []float32, own bool) (*Assessment, error) {
	v, err := w.Current(id)
	if err != nil {
		return nil, err
	}
	if own {
		_, ok, err := getVersion(w.tx, id, w.branch, v.text())
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("the text of %s was not written on branch %s, so changing its embedding would affect other branches", id, aql.Name(w.branch))
		}
	}
	if err := w.embed(v, e); err != nil {
		return nil, err
	}
	return w.Assess(id)
}

// TextChanged reports whether a claim's current version has text of its own, so
// that embeddings of earlier versions do not apply.
func (w *Writer) TextChanged(id string) (bool, error) {
	c, err := w.Current(id)
	return err == nil && c.Text == 0, err
}

// restsOn reports whether claim id depends, at any distance, on target.
func (w *Writer) restsOn(id, target string, seen map[string]bool) (bool, error) {
	if id == target {
		return true, nil
	}
	if seen[id] {
		return false, nil
	}
	seen[id] = true
	c, err := w.Current(id)
	if err != nil {
		return false, err
	}
	for _, p := range c.Premises {
		if yes, err := w.restsOn(p.ID, target, seen); yes || err != nil {
			return yes, err
		}
	}
	return false, nil
}

// Confirm records that a claim proved right, which raises trust in its source.
func (w *Writer) Confirm(id, reason string) (*Assessment, error) {
	v, err := w.edit(id, "confirm", reason)
	if err != nil {
		return nil, err
	}
	v.Outcome = "confirmed"
	if err := w.write(v, false); err != nil {
		return nil, err
	}
	return w.Assess(id)
}

// Validate records that a claim still follows from its premises as they are now.
func (w *Writer) Validate(id string) (*Assessment, error) {
	v, err := w.edit(id, "validate", "")
	if err != nil {
		return nil, err
	}
	if len(v.Premises)+len(v.Records) == 0 {
		return nil, fmt.Errorf("%s rests on no other claims or records, so there is nothing to validate it against", id)
	}
	var ids []string
	for _, p := range v.Premises {
		ids = append(ids, p.ID)
	}
	if v.Premises, err = w.premises(ids); err != nil {
		return nil, err
	}
	if err := w.repin(v); err != nil {
		return nil, err
	}
	if err := w.admit(v); err != nil {
		return nil, err
	}
	if err := w.write(v, false); err != nil {
		return nil, err
	}
	return w.Assess(id)
}

// Invalidate withdraws a claim. If wrong is set, trust in its source falls.
func (w *Writer) Invalidate(id, reason string, wrong bool) error {
	v, err := w.edit(id, "invalidate", reason)
	if err != nil {
		return err
	}
	v.Invalid, v.Rev, v.Outcome = true, 0, ""
	if wrong {
		v.Outcome = "refuted"
	}
	return w.write(v, false)
}
