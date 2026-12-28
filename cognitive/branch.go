package cognitive

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

const (
	Main      = "main"
	Open      = "open"
	Merged    = "merged"
	Discarded = "discarded"
)

// Branch is a line of knowledge that forked from its parent at a point in time
// and does not see the parent's later changes.
type Branch struct {
	Name, Parent string
	Fork         uint64
	Agent        string // creator
	State        string
	At           time.Time
}

// Init creates the main branch and the word index if they are missing, and gives the claims
// of an earlier version their present keys.
func Init(tx *engine.Tx, now time.Time) error {
	if err := renumber(tx); err != nil {
		return err
	}
	if err := initWords(tx); err != nil {
		return err
	}
	_, ok, err := kv.Get[Branch](tx, kv.Branches, Main)
	if err != nil {
		return err
	}
	if ok { // open branches from before records had them start from the records as they are
		all, err := Branches(tx)
		for _, b := range all {
			if err == nil && b.State == Open && b.Name != Main {
				err = record.Fork(tx, b.Name, b.Parent)
			}
		}
		return err
	}
	return kv.Put(tx, kv.Branches, Main, Branch{Name: Main, State: Open, At: now.UTC()})
}

var branches kv.Cache[Branch]

func GetBranch(tx *engine.Tx, name string) (Branch, error) {
	b, err := branches.Get(tx, kv.Branches, name, func(b []byte) (*Branch, error) {
		var out Branch
		return &out, json.Unmarshal(b, &out)
	})
	if err != nil {
		return Branch{}, err
	}
	if b == nil {
		return Branch{}, fmt.Errorf("branch %s does not exist", aql.Name(name))
	}
	return *b, nil
}

func Branches(tx *engine.Tx) (out []Branch, err error) {
	err = kv.Scan(tx, kv.Branches, "", func(_ string, b Branch) error { out = append(out, b); return nil })
	return out, err
}

func openBranch(tx *engine.Tx, name string) (Branch, error) {
	b, err := GetBranch(tx, name)
	if err == nil && b.State != Open {
		err = fmt.Errorf("branch %s is %s", aql.Name(name), b.State)
	}
	return b, err
}

// CreateBranch forks parent as it is now. Names are never reused, because the
// history of a merged or discarded branch is kept.
func CreateBranch(tx *engine.Tx, name, parent, agent string, now time.Time) error {
	if _, ok, err := kv.Get[Branch](tx, kv.Branches, name); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("branch %s already exists", aql.Name(name))
	}
	if _, err := openBranch(tx, parent); err != nil {
		return err
	}
	s, err := kv.Next(tx, now)
	if err != nil {
		return err
	}
	if err := record.Fork(tx, name, parent); err != nil {
		return err
	}
	return kv.Put(tx, kv.Branches, name, Branch{name, parent, s.Seq, agent, Open, s.At})
}

// closeBranch ends a branch, refusing if others still depend on it.
func closeBranch(tx *engine.Tx, b Branch, state string) error {
	if b.Name == Main {
		return fmt.Errorf("the main branch cannot be %s", state)
	}
	all, err := Branches(tx)
	if err != nil {
		return err
	}
	for _, c := range all {
		if c.Parent == b.Name && c.State == Open {
			return fmt.Errorf("branch %s still has an open branch, %s", aql.Name(b.Name), aql.Name(c.Name))
		}
	}
	if err := record.Close(tx, b.Name, b.Parent); err != nil {
		return err
	}
	b.State = state
	return kv.Put(tx, kv.Branches, b.Name, b)
}

func DiscardBranch(tx *engine.Tx, name string) (parent string, err error) {
	b, err := openBranch(tx, name)
	if err != nil {
		return "", err
	}
	return b.Parent, closeBranch(tx, b, Discarded)
}

// Conflict is a reason a branch's claim cannot simply be merged.
type Conflict struct {
	Claim, Other string
	Kind         string // "edit", "contradiction", "premise" or "record"
	Text         string
}

// MergeConflict lists everything that stops a merge.
type MergeConflict struct{ Conflicts []Conflict }

func (e *MergeConflict) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "merge stopped by %d conflict(s); nothing was changed", len(e.Conflicts))
	for _, c := range e.Conflicts {
		b.WriteString("\n  " + c.Text)
	}
	b.WriteString("\nresolve them on the branch, or add PREFER BRANCH or PREFER TARGET")
	return b.String()
}

type merge struct {
	b             Branch
	src, dst, old *View // the branch; its parent now; its parent at the fork
	ids           []string
	changed       map[string]bool // claims that would be written to the parent
}

func newMerge(tx *engine.Tx, name string, now time.Time) (*merge, error) {
	b, err := openBranch(tx, name)
	if err != nil {
		return nil, err
	}
	if b.Name == Main {
		return nil, fmt.Errorf("main has no parent to merge into")
	}
	m := &merge{b: b, changed: map[string]bool{}}
	if m.src, err = NewView(tx, name, now); err != nil {
		return nil, err
	}
	if m.dst, err = NewView(tx, b.Parent, now); err != nil {
		return nil, err
	}
	if m.old, err = viewAt(tx, b.Parent, b.Fork, now); err != nil {
		return nil, err
	}
	ids, err := kv.Added(tx, kv.ByBranch, kv.Key(name, ""))
	if err != nil {
		return nil, err
	}
	slices.SortFunc(ids, kv.CompareClaims)
	ids = slices.Compact(ids)
	for _, id := range ids {
		s, t, o, err := m.versions(id)
		if err != nil {
			return nil, err
		}
		// Re-confirming content that the parent has since replaced is moot.
		if o != nil && s.Rev == o.Rev && t.Rev != o.Rev {
			continue
		}
		m.ids = append(m.ids, id)
		m.changed[id] = true
	}
	return m, nil
}

func (m *merge) versions(id string) (src, dst, old *Version, err error) {
	if src, err = m.src.Current(id); err != nil {
		return
	}
	if dst, err = m.dst.find(id); err != nil {
		return
	}
	old, err = m.old.find(id)
	return
}

// conflicts compares the claims still to be merged with the parent.
func (m *merge) conflicts() ([]Conflict, error) {
	var out []Conflict
	into := aql.Name(m.b.Parent)
	for _, id := range m.ids {
		if !m.changed[id] {
			continue
		}
		s, t, o, err := m.versions(id)
		if err != nil {
			return nil, err
		}
		if t != nil && t.Rev != o.Rev {
			out = append(out, Conflict{id, id, "edit", fmt.Sprintf("%s was changed on both sides: %s here, %s on %s", id, describe(s), describe(t), into)})
			continue
		}
		if s.Invalid {
			continue
		}
		peers, err := m.dst.about(s.Subject, s.Attribute)
		if err != nil {
			return nil, err
		}
		for _, pid := range peers {
			if m.changed[pid] {
				continue // the branch has its own view of that claim
			}
			p, err := m.dst.find(pid)
			if err != nil {
				return nil, err
			}
			if p == nil || !contradicts(s, p) {
				continue
			}
			if st, _, err := m.dst.standing(pid); err != nil {
				return nil, err
			} else if st == Active {
				out = append(out, Conflict{id, pid, "contradiction", fmt.Sprintf("%s (%s) contradicts %s (%s) on %s", id, s, pid, p, into)})
			}
		}
		for _, pr := range s.Premises {
			if m.changed[pr.ID] {
				continue
			}
			p, err := m.dst.find(pr.ID)
			if err != nil {
				return nil, err
			}
			if p == nil {
				out = append(out, Conflict{id, pr.ID, "premise", fmt.Sprintf("%s rests on %s, which is not being merged", id, pr.ID)})
			} else if p.Rev != pr.Rev {
				if was, err := m.src.find(pr.ID); err != nil {
					return nil, err
				} else if was != nil && was.Rev == pr.Rev { // not already stale on the branch
					out = append(out, Conflict{id, pr.ID, "premise", fmt.Sprintf("%s rests on %s, which has changed on %s: now %s", id, pr.ID, into, describe(p))})
				}
			}
		}
	}
	return out, nil
}

func describe(v *Version) string {
	if v.Invalid {
		return "invalidated"
	}
	return v.String()
}

// PreviewMerge returns the claims a merge would write and what would stop it.
func PreviewMerge(tx *engine.Tx, name string, now time.Time) ([]*Assessment, []record.Change, []Conflict, error) {
	m, err := newMerge(tx, name, now)
	if err != nil {
		return nil, nil, nil, err
	}
	changes, rcs, err := m.records()
	if err != nil {
		return nil, nil, nil, err
	}
	var out []*Assessment
	for _, id := range m.ids {
		a, err := m.src.Assess(id)
		if err != nil {
			return nil, nil, nil, err
		}
		out = append(out, a)
	}
	c, err := m.conflicts()
	return out, changes, append(c, rcs...), err
}

// records returns what the branch did to records, and which of it conflicts.
func (m *merge) records() ([]record.Change, []Conflict, error) {
	changes, err := record.Changes(m.src.tx, m.b.Name, m.b.Parent)
	var out []Conflict
	for _, c := range changes {
		if c.Conflict != "" {
			out = append(out, Conflict{Kind: "record", Text: c.Conflict})
		}
	}
	return changes, out, err
}

// MergeResult reports what a merge did.
type MergeResult struct {
	Into       string
	Merged     []string
	Skipped    []string // branch claims dropped in favour of the parent
	Superseded []string // parent claims invalidated in favour of the branch
	Records    []aql.RecordRef
	Dropped    int // changes to records dropped, at least in part, in favour of the parent
}

// MergeBranch moves a branch's changes to its parent and closes it. With prefer
// empty, any conflict stops it.
func MergeBranch(tx *engine.Tx, name, prefer, agent string, now time.Time) (*MergeResult, error) {
	m, err := newMerge(tx, name, now)
	if err != nil {
		return nil, err
	}
	res := &MergeResult{Into: m.b.Parent}
	cs, err := m.conflicts()
	if err != nil {
		return nil, err
	}
	superseded := map[string]string{}
	switch prefer {
	case "":
		_, rcs, err := m.records()
		if err != nil {
			return nil, err
		}
		if cs = append(cs, rcs...); len(cs) > 0 {
			return nil, &MergeConflict{cs}
		}
	case "BRANCH":
		for _, c := range cs {
			if c.Kind == "contradiction" {
				superseded[c.Other] = c.Claim
			}
		}
	case "TARGET":
		// Dropping a claim can expose more: others may rest on it, or it may
		// have removed a contradiction. Each round drops at least one.
		for len(cs) > 0 {
			for _, c := range cs {
				if m.changed[c.Claim] {
					delete(m.changed, c.Claim)
					res.Skipped = append(res.Skipped, c.Claim)
				}
			}
			if cs, err = m.conflicts(); err != nil {
				return nil, err
			}
		}
	}

	// Records first, so that claims are judged by them as merged.
	if res.Records, res.Dropped, err = record.Merge(tx, name, m.b.Parent, prefer == "BRANCH"); err != nil {
		return nil, err
	}
	w, err := NewWriter(tx, m.b.Parent, agent, now)
	if err != nil {
		return nil, err
	}
	for _, id := range m.ids {
		if !m.changed[id] {
			continue
		}
		s, err := m.src.Current(id)
		if err != nil {
			return nil, err
		}
		v := *s // keeps Rev, so claims resting on it stay valid
		v.Op, v.Reason = "merge", "merged from "+m.b.Name+" by "+agent
		if s.Reason != "" {
			v.Reason = s.Reason + " (" + v.Reason + ")"
		}
		if err := w.write(&v, false); err != nil {
			return nil, err
		}
		res.Merged = append(res.Merged, id)
	}
	for id := range superseded {
		res.Superseded = append(res.Superseded, id)
	}
	sort.Strings(res.Superseded)
	for _, id := range res.Superseded {
		if err := w.Invalidate(id, "superseded by "+superseded[id]+" when "+m.b.Name+" was merged", false); err != nil {
			return nil, err
		}
	}
	return res, closeBranch(tx, m.b, Merged)
}
