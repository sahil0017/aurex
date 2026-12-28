package cognitive

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// recallAll is RECALL without indexes, headers or stopping early.
func (v *View) recallAll(q aql.Recall) (*Recalled, error) {
	v, err := v.AsOf(q.AsOf)
	if err != nil {
		return nil, err
	}
	v = v.ValidAt(q.ValidAt)
	var found []*Assessment
	err = v.Each("", "", func(a *Assessment) error {
		if (q.Subject == "" || a.Subject == q.Subject) && (!q.RequireEvidence || len(a.Evidence) > 0) && meets(q.Where, a) {
			found = append(found, a)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	near := q.Near != nil || q.NearClaim != ""
	like := map[string]float64{}
	if near {
		all := map[string][]float32{}
		err := kv.Scan(v.tx, "test/vectors", "", func(k string, x []float32) error { all[k] = x; return nil })
		if err != nil {
			return nil, err
		}
		of := func(c *Version) []float32 { return all[c.ID+"\x00"+c.searchable()] }
		to := q.Near
		if q.NearClaim != "" {
			c, err := v.Current(q.NearClaim)
			if err != nil {
				return nil, err
			}
			if to = of(c); to == nil {
				return nil, errors.New("no embedding")
			}
		}
		cos := func(a, b []float32) float64 {
			var ab, aa, bb float64
			for i := range a {
				ab, aa, bb = ab+float64(a[i])*float64(b[i]), aa+float64(a[i])*float64(a[i]), bb+float64(b[i])*float64(b[i])
			}
			return ab / math.Sqrt(aa*bb)
		}
		var rest []*Assessment
		for _, a := range found {
			if a.ID == q.NearClaim {
				continue
			}
			if x := of(a.Version); x != nil {
				like[a.ID] = max(0, cos(to, x))
			}
			rest = append(rest, a)
		}
		found = rest
		if q.Limit == 0 && q.Budget == 0 {
			q.Limit = NearLimit
		}
	}
	score := map[string]float64{}
	if want := distinct(q.Matching); q.Matching != "" {
		freq := map[string]int{}
		var with []*Assessment
		has := func(a *Assessment, w string) bool { return slices.Contains(distinct(a.searchable()), w) }
		for _, a := range found {
			any := false
			for _, w := range want {
				if has(a, w) {
					freq[w]++
					any = true
				}
			}
			if any {
				with = append(with, a)
			}
		}
		all := with
		if near {
			all = found
		}
		var kept []*Assessment
		for _, a := range all {
			var got, total float64
			for _, w := range want {
				x := math.Log(1 + float64(len(with)+1)/float64(freq[w]+1))
				total += x
				if has(a, w) {
					got += x
				}
			}
			if score[a.ID] = 0; got > 0 {
				score[a.ID] = got / total
			}
			if near {
				score[a.ID] = (score[a.ID] + like[a.ID]) / 2
			}
			if score[a.ID] > 0 {
				kept = append(kept, a)
			}
		}
		found = kept
	} else {
		var kept []*Assessment
		for _, a := range found {
			score[a.ID] = 1
			if near {
				score[a.ID] = like[a.ID]
			}
			if score[a.ID] > 0 {
				kept = append(kept, a)
			}
		}
		found = kept
	}
	out := &Recalled{Hidden: map[string]int{}}
	var usable []*Assessment
	for _, a := range found {
		if q.All || a.State == Active || a.State == Disputed || q.Stale && a.State == Stale {
			usable = append(usable, a)
		} else {
			out.Hidden[a.State]++
		}
	}
	sort.SliceStable(usable, func(i, j int) bool {
		a, b := usable[i], usable[j]
		if x, y := score[a.ID]*a.Confidence, score[b.ID]*b.Confidence; x != y {
			return x > y
		}
		return a.Rev > b.Rev
	})
	if q.Limit > 0 && len(usable) > q.Limit {
		usable = usable[:q.Limit]
	}
	for _, a := range usable {
		if n := EstimateTokens(a); q.Budget > 0 && out.Tokens+n > q.Budget {
			out.OverBudget++
		} else {
			out.Tokens += n
			out.Claims = append(out.Claims, a)
		}
	}
	return out, nil
}

// checkTrust compares the record of each source with a count over all claims.
func checkTrust(tx *engine.Tx, branch string, now time.Time) error {
	v, err := NewView(tx, branch, now)
	if err != nil {
		return err
	}
	want := map[string]Source{}
	err = v.Each("", "", func(a *Assessment) error {
		s := want[a.Source]
		s.Claims++
		switch a.Outcome {
		case "confirmed":
			s.Right++
		case "refuted":
			s.Wrong++
		}
		want[a.Source] = s
		return nil
	})
	if err != nil {
		return err
	}
	got, err := v.Sources()
	if err != nil {
		return err
	}
	for _, s := range got {
		if w := want[s.Name]; len(got) != len(want) || s.Claims != w.Claims || s.Right != w.Right || s.Wrong != w.Wrong {
			return fmt.Errorf("on %s, source %s is %+v, should be %+v", branch, s.Name, s, w)
		}
	}
	return nil
}

// RECALL gives exactly what reading and judging every claim gives, on every branch
// and at past times, including after indexes and headers are rebuilt.
func TestRecallMatchesFullRead(t *testing.T) {
	long := strings.Repeat("é", 40) // 80 bytes, so cut in the index
	vocab := []string{"Revenue", "growth", "acme", "risk", "Über", "42", "東京", long, long + "x", "q3"}
	wheres := []string{"confidence >= 0.5", "confidence > 0.3 AND kind = 'observation'", "source = 's1' OR confidence < 0.4",
		"kind != 'fact' AND note IS NULL", "state = 'stale'", "NOT (source = 's2') AND confidence >= 0.2", "confidence = 0.8", "confidence < 0.4", "source IS NULL", "kind > 3"}
	hits, saved, over, hidden, compared, grouped := 0, 0, 0, 0, 0, 0
	defer func(a, b, c, d int) { firstLook, lookShare, lookEach, firstRead = a, b, c, d }(firstLook, lookShare, lookEach, firstRead)
	firstLook, lookShare, lookEach, firstRead = 1, 1000, 1, 1
	for seed := range int64(25) {
		r := rand.New(rand.NewSource(seed))
		db, err := engine.Open("/db", engine.Options{FS: vfs.NewMem()})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		update := func(fn func(tx *engine.Tx) error) {
			t.Helper()
			now = now.Add(time.Second)
			if err := db.Update(fn); err != nil {
				t.Fatal(err)
			}
		}
		setup := func(tx *engine.Tx) error {
			if err := kv.Init(tx); err != nil {
				return err
			}
			if _, err := tx.CreateCollection("test/vectors"); err != nil && !errors.Is(err, engine.ErrCollectionExists) {
				return err
			}
			return Init(tx, now)
		}
		update(setup)
		rt := router.New([]int{0, 200, 1 << 20}[seed%3])
		rt.GroupFrom = 1
		// Quarters are exact, but likeness still rounds, so ties are avoided by
		// giving the last number many values.
		embedding := func() []float32 {
			return []float32{float32(r.Intn(9)-4) / 4, float32(r.Intn(9)-4) / 4, float32(1+r.Intn(10000)) / 10007}
		}
		// note keeps a plain copy of what each text's embedding should be.
		note := func(tx *engine.Tx, w *Writer, id string, e []float32) error {
			c, err := w.Current(id)
			if err != nil {
				return err
			}
			return kv.Put(tx, "test/vectors", id+"\x00"+c.searchable(), e)
		}
		phrase := func(n int) string {
			var w []string
			for range n {
				w = append(w, vocab[r.Intn(len(vocab))])
			}
			return strings.Join(w, "-")
		}
		branches := []string{Main}
		var ids []string
		var times []time.Time
		compare := func() {
			t.Helper()
			for _, br := range branches {
				if err := db.View(func(tx *engine.Tx) error { return checkTrust(tx, br, now) }); err != nil {
					t.Fatalf("seed %d: %v", seed, err)
				}
			}
			for range 25 {
				q := aql.Recall{Matching: phrase(1 + r.Intn(3)), Stale: r.Intn(2) == 0, All: r.Intn(3) == 0}
				if r.Intn(3) == 0 {
					q.Matching = ""
				}
				if r.Intn(5) == 0 {
					q.Subject = phrase(1)
				}
				switch r.Intn(6) {
				case 0, 1:
					q.Near = embedding()
				case 2:
					q.NearClaim = ids[r.Intn(len(ids))]
				}
				if r.Intn(2) == 0 {
					q.Limit = 1 + r.Intn(6)
				}
				if r.Intn(2) == 0 {
					q.Budget = 20 + r.Intn(300)
				}
				q.RequireEvidence = r.Intn(4) == 0
				if r.Intn(3) == 0 {
					w := wheres[r.Intn(len(wheres))]
					st, err := aql.Parse("RECALL * WHERE " + w)
					if err != nil {
						t.Fatal(err)
					}
					q.Where = st[0].(aql.Recall).Where
				}
				if r.Intn(4) == 0 {
					at := now.Add(time.Duration(r.Intn(80)-40) * time.Second)
					q.ValidAt = &at
				}
				switch r.Intn(3) {
				case 0:
					q.AsOf = &aql.AsOf{Time: &times[r.Intn(len(times))]}
				case 1:
					q.AsOf = &aql.AsOf{Claim: ids[r.Intn(len(ids))]}
				}
				br := branches[r.Intn(len(branches))]
				err := db.View(func(tx *engine.Tx) error {
					var got [2]*Recalled
					var failed [2]bool
					for i := range got {
						v, err := NewView(tx, br, now)
						if err != nil {
							return err
						}
						v.Router = rt
						if i == 0 {
							got[i], err = v.Recall(q)
						} else {
							got[i], err = v.recallAll(q)
						}
						if err != nil && q.NearClaim != "" {
							got[i], failed[i] = &Recalled{}, true // not visible, or no embedding
						} else if err != nil {
							return err
						}
						compared += got[i].Compared
						got[i].Compared, got[i].Loaded, got[i].Bare = 0, 0, 0
						saved += got[i].Possible - got[i].Read
						got[i].Listed, got[i].Possible, got[i].Read, got[i].Sifting, got[i].Reading = 0, 0, 0, 0, 0
					}
					hits += len(got[1].Claims)
					over += got[1].OverBudget
					hidden += len(got[1].Hidden)
					if failed[0] != failed[1] || !reflect.DeepEqual(got[0], got[1]) {
						return fmt.Errorf("seed %d, %+v on %s:\n%+v\nreading everything gives\n%+v", seed, q, br, got[0], got[1])
					}
					if compare := q.Near != nil || q.NearClaim != "" && !failed[1]; compare {
						n, err := checkApproximate(tx, rt, br, now, q)
						if err != nil {
							return fmt.Errorf("seed %d, %+v on %s: %w", seed, q, br, err)
						}
						grouped += n
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		for i := range 60 {
			br := branches[r.Intn(len(branches))]
			update(func(tx *engine.Tx) error {
				if i%20 == 19 {
					name := fmt.Sprintf("b%d", i)
					branches = append(branches, name)
					return CreateBranch(tx, name, br, "user", now)
				}
				w, err := NewWriter(tx, br, "user", now)
				if err != nil {
					return err
				}
				if len(ids) > 0 && r.Intn(3) == 0 {
					id := ids[r.Intn(len(ids))]
					if c, err := w.find(id); err != nil || c == nil || c.Invalid {
						return err
					} else if s, _, err := w.standing(id); err != nil || s != Active && len(c.Premises) > 0 {
						return err // revising it would be refused
					}
					switch r.Intn(6) {
					case 5:
						e := embedding()
						if _, err := w.Embed(id, e, false); err != nil {
							return err
						}
						return note(tx, w, id, e)
					case 0:
						return w.Invalidate(id, "", r.Intn(2) == 0)
					case 1:
						_, err = w.Confirm(id, "")
					default:
						n := phrase(1)
						src := fmt.Sprintf("s%d", r.Intn(3))
						_, err = w.Revise(aql.Revise{ID: id, Value: &aql.Value{V: phrase(2)}, Details: aql.Details{Note: &n, Source: &src}})
					}
					return err
				}
				d := aql.Details{}
				if r.Intn(3) > 0 {
					d.Evidence = []string{phrase(2)}
				}
				if r.Intn(2) == 0 {
					x := float64(r.Intn(11)) / 10
					d.Confidence = &x
				}
				if r.Intn(2) == 0 {
					x := fmt.Sprintf("s%d", r.Intn(3))
					d.Source = &x
				}
				if r.Intn(2) == 0 {
					d.Embedding = embedding()
				}
				if r.Intn(4) == 0 {
					from := now.Add(time.Duration(r.Intn(40)-20) * time.Second)
					until := from.Add(time.Duration(1+r.Intn(40)) * time.Second)
					d.From, d.Until = &from, &until
				}
				if len(ids) > 0 && r.Intn(3) == 0 {
					id := ids[r.Intn(len(ids))]
					if c, err := w.find(id); err != nil {
						return err
					} else if c != nil {
						if s, _, err := w.standing(id); err != nil {
							return err
						} else if s == Active {
							d.Premises = []string{id}
						}
					}
				}
				a, err := w.Remember(aql.Remember{Subject: phrase(1), Attribute: "a", Many: r.Intn(2) == 0, Value: aql.Value{V: phrase(1)}, Details: d})
				if err != nil {
					return err
				}
				ids = append(ids, a.ID)
				if d.Embedding != nil {
					return note(tx, w, a.ID, d.Embedding)
				}
				return nil
			})
			times = append(times, now)
		}
		// Merging keeps content that only the branch had indexed.
		last := branches[len(branches)-1]
		update(func(tx *engine.Tx) error { _, err := MergeBranch(tx, last, "BRANCH", "user", now); return err })
		times = append(times, now)
		compare()

		// A database from before the index existed gets one when opened.
		update(func(tx *engine.Tx) error {
			if err := tx.DropCollection(kv.Words); err != nil {
				return err
			}
			c, err := tx.Collection(kv.Meta)
			if err != nil {
				return err
			}
			return c.Delete([]byte("words indexed"))
		})
		update(setup)
		compare()
		db.Close()
	}
	t.Logf("%d claims returned, %d reads avoided, %d over budget, %d hidden, %d embeddings compared, %d approximate answers", hits, saved, over, hidden, compared, grouped)
	if min(hits, saved, over, hidden, compared, 2*grouped) < 200 {
		t.Fatal("too few of these to test much")
	}
}

// checkApproximate checks that an approximate answer is as long as the exact one, and has
// only claims that qualify, in the right order. It returns 1 if the answer was not exact.
func checkApproximate(tx *engine.Tx, rt *router.Router, branch string, now time.Time, q aql.Recall) (int, error) {
	ask := func(q aql.Recall) (*Recalled, error) {
		v, err := NewView(tx, branch, now)
		if err != nil {
			return nil, err
		}
		v.Router = rt
		return v.Recall(q)
	}
	limit := q.Limit
	if limit == 0 {
		limit = NearLimit
	}
	q.Budget, q.Limit = 0, 1<<30
	all, err := ask(q)
	if err != nil {
		return 0, err
	}
	q.Limit, q.Approximate = limit, true
	if _, err := ask(q); err != nil { // may have groups made for the next
		return 0, err
	}
	rt.WaitForGroups()
	got, err := ask(q)
	if err != nil {
		return 0, err
	}
	if want := min(limit, len(all.Claims)); len(got.Claims) != want {
		return 0, fmt.Errorf("approximately, %d claims, not %d", len(got.Claims), want)
	}
	rest := all.Claims
	for i, c := range got.Claims {
		at := slices.IndexFunc(rest, func(a *Assessment) bool { return reflect.DeepEqual(a, c) })
		if at < 0 || at > 0 && got.Of == 0 {
			return 0, fmt.Errorf("approximately, claim %d is %+v, of %d embeddings", i+1, c, got.Of)
		}
		rest = rest[at+1:]
	}
	return min(got.Of, 1), nil
}
