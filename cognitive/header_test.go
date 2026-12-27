package cognitive

import (
	"errors"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

func TestHeaderKeepsEverything(t *testing.T) {
	far := time.Date(9999, 12, 31, 23, 59, 59, 999, time.UTC)
	old := time.Date(1, 1, 1, 0, 0, 0, 1, time.UTC)
	v := &Version{ID: "k1", Rev: 1 << 60, At: far, Subject: "s", Attribute: "a", Value: aql.Value{V: "x"}, Kind: Decision, Conf: 0.1,
		Source: "東京", Evidence: []string{"e"}, From: &old, Until: &far, Outcome: "refuted", Invalid: true, Records: []RecordPremise{{}}}
	b, err := v.header()
	if err != nil {
		t.Fatal(err)
	}
	h, err := parseHeader(b)
	if err != nil {
		t.Fatal(err)
	}
	if h.rev != v.Rev || !h.at.Equal(far) || h.kind != Decision || h.conf != 0.1 || h.source != v.Source || !h.from.Equal(old) ||
		!h.until.Equal(far) || h.outcome != refuted || !h.invalid || !h.evidence || !h.rests || h.tokens != EstimateTokens(&Assessment{Version: v}) {
		t.Fatalf("got %+v", h)
	}
	fixed := len(b) - len(v.Source)
	for n := range fixed {
		if _, err := parseHeader(b[:n]); err == nil {
			t.Fatalf("accepted a header cut to %d of %d bytes", n, fixed)
		}
	}
}

// An outcome counts for the source a claim has now, not one it had before.
func TestTrustFollowsSource(t *testing.T) {
	db, err := engine.Open("/db", engine.Options{FS: vfs.NewMem()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a, b, id := "a", "b", ""
	for i, step := range []func(w *Writer) error{
		func(w *Writer) error {
			x, err := w.Remember(aql.Remember{Subject: "s", Attribute: "x", Value: aql.Value{V: "1"}, Details: aql.Details{Source: &a}})
			if err == nil {
				id = x.ID
			}
			return err
		},
		func(w *Writer) error { _, err := w.Confirm(id, ""); return err },
		func(w *Writer) error {
			_, err := w.Revise(aql.Revise{ID: id, Details: aql.Details{Source: &b}})
			return err
		},
		func(w *Writer) error { return w.Invalidate(id, "", true) },
	} {
		err := db.Update(func(tx *engine.Tx) error {
			if i == 0 {
				if err := errors.Join(kv.Init(tx), Init(tx, now)); err != nil {
					return err
				}
			}
			w, err := NewWriter(tx, Main, "user", now)
			if err != nil {
				return err
			}
			return step(w)
		})
		if err != nil {
			t.Fatal(i, err)
		}
	}
	_ = db.View(func(tx *engine.Tx) error {
		v, err := NewView(tx, Main, now)
		if err != nil {
			t.Fatal(err)
		}
		if _, right, wrong, err := v.Trust(a); right+wrong != 0 || err != nil {
			t.Errorf("a has %d right and %d wrong, %v", right, wrong, err)
		}
		if _, right, wrong, err := v.Trust(b); right != 0 || wrong != 1 || err != nil {
			t.Errorf("b has %d right and %d wrong, %v", right, wrong, err)
		}
		return nil
	})
}
