package cognitive

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

// States, from best to worst.
const (
	Active      = "active"
	Disputed    = "disputed"    // contradicted by another usable claim
	Stale       = "stale"       // something it rests on has changed
	Pending     = "pending"     // not valid yet
	Expired     = "expired"     // no longer valid
	Invalidated = "invalidated" // withdrawn
)

// Assessment is a claim with a judgement of whether it can be relied on.
type Assessment struct {
	*Version
	State     string
	Because   string   // why the state is not active
	Conflicts []string // claims that contradict it
	// Confidence is the author's confidence, times trust in the source, times
	// the lowest confidence among the premises.
	Confidence float64
}

type bound struct {
	branch string
	seq    uint64 // latest visible
}

// View is knowledge as seen from a branch at a moment.
type View struct {
	tx     *engine.Tx
	branch string
	chain  []bound    // the branch, then its ancestors up to each fork
	known  *time.Time // latest write time visible, if limited
	now    time.Time  // when validity is judged
	past   bool       // records keep no history, so past views do not check them

	cache    map[string]*Version
	states   map[string][2]string // state and reason, ignoring disputes
	visiting map[string]bool
	heads    map[string]*header // nil if the claim is not visible
	allHeads bool               // heads is complete
	records  map[string]track   // by source

	// Router holds embeddings in memory. Nil reads them from the store.
	Router *router.Router
}

// track is how a source's checked claims turned out.
type track struct{ right, wrong int }

func (v *View) routes() *router.Router {
	if v.Router == nil {
		v.Router = router.New(0)
	}
	return v.Router
}

func (v *View) reset() {
	v.cache, v.states, v.visiting = nil, nil, nil // made when needed: many statements use few
	v.heads, v.allHeads = nil, false
	v.records = nil
}

// keep sets an entry of a map that may not have been made yet.
func keep[T any](m *map[string]T, key string, x T) {
	if *m == nil {
		*m = map[string]T{}
	}
	(*m)[key] = x
}

func NewView(tx *engine.Tx, branch string, now time.Time) (*View, error) {
	return viewAt(tx, branch, math.MaxUint64, now)
}

func viewAt(tx *engine.Tx, branch string, seq uint64, now time.Time) (*View, error) {
	v := &View{tx: tx, branch: branch, now: now}
	v.reset()
	for name := branch; name != ""; {
		b, err := GetBranch(tx, name)
		if err != nil {
			return nil, err
		}
		v.chain = append(v.chain, bound{name, seq})
		seq = min(seq, b.Fork)
		name = b.Parent
	}
	return v, nil
}

// AsOf returns the view at a past time, or as it was to whoever made a claim,
// on the branch where they made it.
func (v *View) AsOf(a *aql.AsOf) (*View, error) {
	if a == nil {
		return v, nil
	}
	if a.Time != nil {
		if err := v.remembers(*a.Time); err != nil {
			return nil, err
		}
		c := *v
		c.known, c.now, c.past = a.Time, *a.Time, true
		c.reset()
		return &c, nil
	}
	o, ok, err := v.origin(a.Claim)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("claim %s does not exist", a.Claim)
	}
	first, ok, err := getVersion(v.tx, a.Claim, o.Branch, o.Seq)
	if err != nil || !ok {
		return nil, fmt.Errorf("%w: origin of %s: %v", engine.ErrCorrupt, a.Claim, err)
	}
	if err := v.remembers(first.At); err != nil {
		return nil, err
	}
	c, err := viewAt(v.tx, o.Branch, o.Seq, first.At)
	if err == nil {
		c.past, c.Router = true, v.Router
	}
	return c, err
}

// ValidAt returns the same knowledge judged at another moment.
func (v *View) ValidAt(t *time.Time) *View {
	if t == nil {
		return v
	}
	c := *v
	c.now = *t
	c.reset()
	return &c
}

// History returns every visible version of a claim, oldest first.
func (v *View) History(id string) ([]*Version, error) {
	var out []*Version
	err := kv.Scan(v.tx, kv.Claims, id+"\x00", func(_ string, x Version) error {
		for _, b := range v.chain {
			if x.Branch == b.branch && x.Seq <= b.seq && (v.known == nil || !x.At.After(*v.known)) {
				out = append(out, &x)
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, err
}

// find returns the current version of a claim, or nil. A branch forks from a
// fixed point, so its own versions are always later than those it inherits.
func (v *View) find(id string) (*Version, error) {
	if c, ok := v.cache[id]; ok {
		return c, nil
	}
	h, err := v.History(id)
	if err != nil {
		return nil, err
	}
	var c *Version
	if len(h) > 0 {
		c = h[len(h)-1]
	}
	keep(&v.cache, id, c)
	return c, nil
}

// Current is find for a claim that must exist.
func (v *View) Current(id string) (*Version, error) {
	c, err := v.find(id)
	if err == nil && c == nil {
		err = fmt.Errorf("claim %s does not exist on branch %s", id, aql.Name(v.branch))
	}
	return c, err
}

// standing judges a claim on its own and through its premises.
func (v *View) standing(id string) (state, because string, err error) {
	if s, ok := v.states[id]; ok {
		return s[0], s[1], nil
	}
	if v.visiting[id] { // possible only when merges combine opposite derivations
		return Stale, "circular reasoning", nil
	}
	c, err := v.Current(id)
	if err != nil {
		return "", "", err
	}
	if len(c.Premises) > 0 {
		keep(&v.visiting, id, true)
		defer delete(v.visiting, id)
	}
	state = Active
	switch {
	case c.Invalid:
		state, because = Invalidated, c.Reason
		if because == "" {
			because = "withdrawn by " + c.Agent
		}
	case c.From != nil && v.now.Before(*c.From):
		state, because = Pending, "valid from "+c.From.Format(time.RFC3339)
	case c.Until != nil && !v.now.Before(*c.Until):
		state, because = Expired, "valid until "+c.Until.Format(time.RFC3339)
	default:
		for _, p := range c.Premises {
			pc, err := v.find(p.ID)
			if err != nil {
				return "", "", err
			}
			if pc == nil {
				state, because = Stale, p.ID+" is missing"
				break
			}
			ps, _, err := v.standing(p.ID)
			if err != nil {
				return "", "", err
			}
			if ps != Active {
				state, because = Stale, p.ID+" is "+ps
				break
			}
			if pc.Rev != p.Rev {
				state, because = Stale, p.ID+" was revised"
				break
			}
		}
	}
	for _, r := range c.Records {
		if state != Active || v.past {
			break
		}
		what, _, err := v.RecordState(r)
		if err != nil {
			return "", "", err
		}
		if what != "" {
			state, because = Stale, r.String()+" was "+what
		}
	}
	keep(&v.states, id, [2]string{state, because})
	return state, because, nil
}

// RecordState compares a record with what a claim relied on. what is "changed",
// "removed" or empty.
func (v *View) RecordState(p RecordPremise) (what, content string, err error) {
	if ok, err := record.Exists(v.tx, p.Collection); err != nil || !ok {
		return "removed", "", err
	}
	branch, err := record.Standing(v.tx, v.branch)
	if err != nil {
		return "", "", err
	}
	_, content, rev, ok, err := record.Get(v.tx, branch, p.ref())
	switch {
	case err != nil:
		return "", "", err
	case !ok:
		return "removed", "", nil
	case rev != p.Rev:
		return "changed", content, nil
	}
	return "", content, nil
}

// contradicts reports whether two claims cannot both hold.
func contradicts(a, b *Version) bool {
	return a.ID != b.ID && a.Subject == b.Subject && a.Attribute == b.Attribute &&
		!a.Many && !b.Many && !a.Invalid && !b.Invalid &&
		a.Kind != Hypothesis && b.Kind != Hypothesis &&
		!aql.Equal(a.Value, b.Value) &&
		(a.Until == nil || b.From == nil || b.From.Before(*a.Until)) &&
		(b.Until == nil || a.From == nil || a.From.Before(*b.Until))
}

// about returns the ids of claims with a subject and, optionally, an attribute.
func (v *View) about(subject, attribute string) ([]string, error) {
	prefix := kv.Key(subject, "")
	if attribute != "" {
		prefix = kv.Key(subject, attribute, "")
	}
	return v.ids(kv.BySubject, prefix)
}

func (v *View) ids(coll, prefix string) ([]string, error) {
	var out []string
	err := kv.ScanKeys(v.tx, coll, prefix, func(k, _ []byte) error {
		out = append(out, string(k[bytes.LastIndexByte(k, 0)+1:]))
		return nil
	})
	return out, err
}

func (v *View) Assess(id string) (*Assessment, error) {
	c, err := v.Current(id)
	if err != nil {
		return nil, err
	}
	a := &Assessment{Version: c}
	if a.State, a.Because, err = v.standing(id); err != nil {
		return nil, err
	}
	if a.State == Active {
		if err := v.dispute(a); err != nil {
			return nil, err
		}
	}
	a.Confidence, err = v.confidence(id)
	return a, err
}

// dispute looks for claims that contradict an active one.
func (v *View) dispute(a *Assessment) error {
	peers, err := v.about(a.Subject, a.Attribute)
	if err != nil {
		return err
	}
	for _, pid := range peers {
		if pid == a.ID {
			continue
		}
		p, err := v.find(pid)
		if err != nil {
			return err
		}
		if p == nil || !contradicts(a.Version, p) {
			continue
		}
		if s, _, err := v.standing(pid); err != nil {
			return err
		} else if s == Active {
			a.Conflicts = append(a.Conflicts, pid)
		}
	}
	if len(a.Conflicts) > 0 {
		a.State, a.Because = Disputed, "contradicted by "+strings.Join(a.Conflicts, ", ")
	}
	return nil
}

// assessNew is Assess for a claim that was just made. Most rest on nothing and have a
// source of which nothing was ever checked, which a transaction needs to find out once.
func (w *Writer) assessNew(c *Version) (*Assessment, error) {
	if len(c.Premises)+len(c.Records) > 0 || c.From != nil || c.Until != nil || c.Invalid {
		return w.Assess(c.ID)
	}
	unchecked := uncheckedKey + c.Source
	if w.tx.Memo[unchecked] == nil {
		ids, err := w.ids(kv.Outcomes, kv.Key(c.Source, ""))
		if err != nil {
			return nil, err
		}
		if len(ids) > 0 {
			return w.Assess(c.ID)
		}
		memo(w.tx, unchecked, true)
	}
	now := *c
	a := &Assessment{Version: &now, State: Active, Confidence: c.Conf}
	return a, w.dispute(a)
}

const uncheckedKey = "unchecked source "

func memo(tx *engine.Tx, key string, v any) {
	if tx.Memo == nil {
		tx.Memo = map[string]any{}
	}
	tx.Memo[key] = v
}

func (v *View) confidence(id string) (float64, error) {
	c, err := v.find(id)
	if err != nil || c == nil {
		return 0, err
	}
	if len(c.Premises) > 0 {
		key := "confidence of " + id
		if v.visiting[key] {
			return 0, nil
		}
		keep(&v.visiting, key, true)
		defer delete(v.visiting, key)
	}
	weakest := 1.0
	for _, p := range c.Premises {
		f, err := v.confidence(p.ID)
		if err != nil {
			return 0, err
		}
		weakest = min(weakest, f)
	}
	t, _, _, err := v.Trust(c.Source)
	return c.Conf * t * weakest, err
}

// trustPrior is how many confirmed claims a new source is assumed to have.
const trustPrior = 4

// Trust is the share of a source's checked claims that proved right, starting
// from an assumption of good faith.
func (v *View) Trust(source string) (trust float64, right, wrong int, err error) {
	t, ok := v.records[source]
	if !ok {
		ids, err := v.ids(kv.Outcomes, kv.Key(source, ""))
		if err != nil {
			return 0, 0, 0, err
		}
		if err := v.loadHeads(len(ids)); err != nil {
			return 0, 0, 0, err
		}
		for _, id := range ids {
			h, err := v.head(id)
			if err != nil {
				return 0, 0, 0, err
			}
			if h == nil || h.source != source {
				continue
			}
			switch h.outcome {
			case confirmed:
				t.right++
			case refuted:
				t.wrong++
			}
		}
		keep(&v.records, source, t)
	}
	return float64(t.right+trustPrior) / float64(t.right+t.wrong+trustPrior), t.right, t.wrong, nil
}

// all returns the ids of every claim on any branch.
func (v *View) all() ([]string, error) {
	var out []string
	err := kv.ScanKeys(v.tx, kv.Headers, "", func(k, _ []byte) error {
		id := k[:max(0, bytes.IndexByte(k, 0))]
		if n := len(out); n == 0 || out[n-1] != string(id) {
			out = append(out, string(id))
		}
		return nil
	})
	return out, err
}

// origin is where a claim was first made: its first version, which is always kept.
type origin struct {
	Branch string
	Seq    uint64
}

func (v *View) origin(id string) (o origin, ok bool, err error) {
	err = kv.ScanKeys(v.tx, kv.Headers, kv.Key(id, ""), func(k, _ []byte) error {
		branch, last, _ := strings.Cut(string(k[len(id)+1:]), "\x00")
		seq, err := kv.VersionSeq(last)
		if err != nil {
			return fmt.Errorf("%w: claim header key", engine.ErrCorrupt)
		}
		if !ok || seq < o.Seq {
			o, ok = origin{branch, seq}, true
		}
		return nil
	})
	return o, ok, err
}

// Each assesses every claim visible in the view.
func (v *View) Each(subject, attribute string, fn func(*Assessment) error) error {
	var ids []string
	var err error
	if subject == "" {
		ids, err = v.all()
	} else {
		ids, err = v.about(subject, attribute)
	}
	if err != nil {
		return err
	}
	return v.each(ids, fn)
}

func (v *View) each(ids []string, fn func(*Assessment) error) error {
	for _, id := range ids {
		if c, err := v.find(id); err != nil {
			return err
		} else if c == nil {
			continue
		}
		a, err := v.Assess(id)
		if err != nil {
			return err
		}
		if err := fn(a); err != nil {
			return err
		}
	}
	return nil
}

// Step is a claim at some distance from the one asked about.
type Step struct {
	Depth int
	*Assessment
}

// Why returns a claim and everything it rests on. A claim reached by several
// routes is shown once.
func (v *View) Why(id string) ([]Step, error) {
	return v.trace([]string{id}, func(a *Assessment) ([]string, error) {
		var out []string
		for _, p := range a.Premises {
			if c, err := v.find(p.ID); err != nil {
				return nil, err
			} else if c != nil {
				out = append(out, p.ID)
			}
		}
		return out, nil
	})
}

// Impact returns a claim and every claim that rests on it.
func (v *View) Impact(id string) ([]Step, error) {
	return v.trace([]string{id}, v.dependents)
}

func (v *View) dependents(a *Assessment) ([]string, error) {
	return v.resting(a.ID, func(c *Version) bool {
		return slices.ContainsFunc(c.Premises, func(p Premise) bool { return p.ID == a.ID })
	})
}

// resting returns the claims listed as depending on something that still do.
func (v *View) resting(on string, does func(*Version) bool) ([]string, error) {
	ids, err := v.ids(kv.Dependents, kv.Key(on, ""))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range ids { // the index also lists former dependents
		c, err := v.find(d)
		if err != nil {
			return nil, err
		}
		if c != nil && !c.Invalid && does(c) {
			out = append(out, d)
		}
	}
	return out, nil
}

// ImpactOfRecords returns every claim that rests on any of the records, which
// must be in stored form.
func (v *View) ImpactOfRecords(refs []aql.RecordRef) ([]Step, error) {
	var ids []string
	for _, r := range refs {
		on := r.String()
		more, err := v.resting(on, func(c *Version) bool {
			return slices.ContainsFunc(c.Records, func(p RecordPremise) bool { return p.String() == on })
		})
		if err != nil {
			return nil, err
		}
		ids = append(ids, more...)
	}
	return v.trace(ids, v.dependents)
}

func (v *View) trace(ids []string, next func(*Assessment) ([]string, error)) ([]Step, error) {
	var out []Step
	seen := map[string]bool{}
	var visit func(string, int) error
	visit = func(id string, depth int) error {
		if seen[id] {
			return nil
		}
		seen[id] = true
		a, err := v.Assess(id)
		if err != nil {
			return err
		}
		out = append(out, Step{depth, a})
		ids, err := next(a)
		if err != nil {
			return err
		}
		for _, n := range ids {
			if err := visit(n, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, id := range ids {
		if err := visit(id, 0); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Source summarises how reliable a source has been.
type Source struct {
	Name                 string
	Claims, Right, Wrong int
	Trust                float64
}

func (v *View) Sources() ([]Source, error) {
	count := map[string]int{}
	err := v.headers("", func(_ string, h *header) { count[h.source]++ })
	if err != nil {
		return nil, err
	}
	var out []Source
	for n, c := range count {
		t, r, w, err := v.Trust(n)
		if err != nil {
			return nil, err
		}
		out = append(out, Source{n, c, r, w, t})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
