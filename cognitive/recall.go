package cognitive

import (
	"cmp"
	"container/heap"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// Recalled is the answer to a RECALL.
type Recalled struct {
	Claims     []*Assessment
	Tokens     int            // estimated size of the claims returned
	Hidden     map[string]int // matching claims left out, by state
	OverBudget int            // matching claims left out for space

	// For EXPLAIN.
	Listed, Possible, Read int // claims whose headers were read, those not ruled out, and those read in full
	Sifting, Reading       time.Duration
	Compared, Loaded       int // embeddings compared, and those not already in memory
	Bare                   int // claims NEAR could not compare, having no embedding
	Of                     int // embeddings there are, if the answer is approximate; Hidden and Bare then leave out claims not looked at
}

// NearLimit is how many claims NEAR returns if no LIMIT or BUDGET is given. Nearly
// every claim is a little like any other, so there is no natural end.
const NearLimit = 10

var recallFields = map[string]func(a *Assessment) any{
	"id":         func(a *Assessment) any { return a.ID },
	"subject":    func(a *Assessment) any { return a.Subject },
	"attribute":  func(a *Assessment) any { return a.Attribute },
	"value":      func(a *Assessment) any { return a.Value.V },
	"kind":       func(a *Assessment) any { return a.Kind },
	"confidence": func(a *Assessment) any { return a.Confidence },
	"source":     func(a *Assessment) any { return a.Source },
	"agent":      func(a *Assessment) any { return a.Agent },
	"state":      func(a *Assessment) any { return a.State },
	"note":       func(a *Assessment) any { return a.Note },
}

func meets(e aql.Expr, a *Assessment) bool {
	return e == nil || e.Eval(func(f string) aql.Value { return aql.Value{V: recallFields[f](a)} }) == aql.True
}

// candidate is a claim that may be in the answer.
type candidate struct {
	id    string
	order int // breaks ties
	h     *header
	a     *Assessment // once read
	score float64     // relevance
	like  float64     // likeness to the embedding asked for, if any
	rank  float64     // relevance times confidence; until read, the most it could be
}

// before puts better claims first: by rank, then the most recent content.
func before(a, b *candidate) int {
	return cmp.Or(cmp.Compare(b.rank, a.rank), cmp.Compare(b.h.rev, a.h.rev), cmp.Compare(a.order, b.order))
}

// ranked is a heap of claims that have been read, best first.
type ranked []*candidate

func (r ranked) Len() int           { return len(r) }
func (r ranked) Less(i, j int) bool { return before(r[i], r[j]) < 0 }
func (r ranked) Swap(i, j int)      { r[i], r[j] = r[j], r[i] }
func (r *ranked) Push(x any)        { *r = append(*r, x.(*candidate)) }
func (r *ranked) Pop() any {
	old := *r
	x := old[len(old)-1]
	*r = old[:len(old)-1]
	return x
}

// Recall finds claims, best first. It gives the answer that reading every claim
// would, unless the query allows an approximate one.
func (v *View) Recall(q aql.Recall) (*Recalled, error) {
	if q.Where != nil {
		err := q.Where.Walk(func(c *aql.Comparison) error {
			c.Field = strings.ToLower(c.Field)
			if recallFields[c.Field] == nil {
				return fmt.Errorf("claims have no field %q", c.Field)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	v, err := v.AsOf(q.AsOf)
	if err != nil {
		return nil, err
	}
	v = v.ValidAt(q.ValidAt)
	start := time.Now()
	near, compare, err := v.near(q)
	if err != nil {
		return nil, err
	}
	if near && q.Limit <= 0 && q.Budget <= 0 {
		q.Limit = NearLimit
	}
	if near && q.Approximate && q.Subject == "" { // a subject's claims are few enough to compare
		out, err := v.approximate(q, compare, start)
		if out != nil || err != nil {
			return out, err
		}
	}
	ids, listed, err := v.reach(q)
	if err != nil {
		return nil, err
	}
	out, _, err := v.recall(q, compare, ids, listed, start)
	return out, err
}

// firstLook is how many embeddings an approximate search compares at first, or one in
// lookShare if that is more, and lookEach how many more for each claim wanted. Of the claims those belong to, firstRead and then
// some for each claim wanted are considered at first. Tests change them.
var firstLook, lookShare, lookEach, firstRead = 5000, 10, 50, 50

// approximate answers from the groups of embeddings most like the one asked for. It looks
// in more of them until the answer is full. It returns nil if that would be all of them,
// or if there are no groups.
func (v *View) approximate(q aql.Recall, compare *comparison, start time.Time) (*Recalled, error) {
	var words []string
	most := 1.0 // relevance of a claim that is exactly alike but was not listed
	if q.Matching != "" {
		var err error
		if words, err = v.containing(q.Matching); err != nil {
			return nil, err
		}
		most = 0.5 // it has none of the words
	}
	for look := max(firstLook, compare.InMemory()/lookShare) + lookEach*q.Limit; ; look *= 4 {
		found, compared, of, ok := compare.Nearest(compare.to, look)
		if !ok || compared >= of {
			return nil, nil
		}
		// Those most alike come first, so only some of the claims need be considered: a
		// claim's rank is at most its likeness.
		for n := firstRead + 4*q.Limit; ; n *= 4 {
			part := found[:min(n, len(found))]
			ids := slices.Clone(words)
			for _, x := range part {
				ids = append(ids, x.ID)
			}
			slices.SortFunc(ids, kv.CompareClaims)
			out, last, err := v.recall(q, compare, slices.Compact(ids), true, start)
			if err != nil {
				return nil, err
			}
			full := out.OverBudget > 0
			if q.Limit > 0 {
				full = len(out.Claims)+out.OverBudget >= q.Limit
			}
			all := len(part) == len(found)
			if full && (all || last >= most*found[len(part)].Like) {
				out.Compared, out.Of = compared, of
				return out, nil
			}
			if all {
				break
			}
		}
	}
}

// recall answers from the claims listed, or from all of them. It reads them in order of
// the best rank their headers allow, and stops once no unread claim could change the
// answer. It also returns the rank of the last claim that was settled.
func (v *View) recall(q aql.Recall, compare *comparison, ids []string, listed bool, start time.Time) (*Recalled, float64, error) {
	out := &Recalled{Hidden: map[string]int{}}
	near := compare != nil
	var err error
	read := func(c *candidate) error {
		if c.a != nil {
			return nil
		}
		out.Read++
		c.a, err = v.Assess(c.id)
		return err
	}

	// 1. Rule claims out by their headers.
	var found []*candidate
	consider := func(id string, h *header) error {
		if h == nil {
			return nil
		}
		out.Listed++
		if q.RequireEvidence && !h.evidence {
			return nil
		}
		trust, _, _, err := v.Trust(h.source)
		if err != nil {
			return err
		}
		c := &candidate{id: id, order: len(found), h: h, score: 1, rank: h.conf * trust}
		if q.Where == nil || possible(q.Where, h, c.rank) {
			found = append(found, c)
		}
		return nil
	}
	if !listed {
		ids = nil
		if err := v.headers("", func(id string, h *header) { keep(&v.heads, id, h); ids = append(ids, id) }); err != nil {
			return nil, 0, err
		}
		v.allHeads = true
	} else if err := v.loadHeads(len(ids)); err != nil {
		return nil, 0, err
	}
	for _, id := range ids {
		h, err := v.head(id)
		if err != nil {
			return nil, 0, err
		}
		if err := consider(id, h); err != nil {
			return nil, 0, err
		}
	}
	out.Possible = len(found)
	if near {
		out.Loaded = compare.Loaded
		var like []*candidate
		for _, c := range found {
			if c.id == q.NearClaim {
				continue
			}
			if u := compare.Get(c.id, c.h.text); u != nil {
				out.Compared++
				c.like = max(0, router.Similarity(compare.to, u))
			} else {
				out.Bare++
			}
			if c.like > 0 || q.Matching != "" {
				c.score = c.like
				like = append(like, c)
			}
		}
		found = like
	}
	out.Sifting = time.Since(start)
	start = time.Now()
	defer func() { out.Reading = time.Since(start) }()

	// 2. Work out how well the words match. With NEAR too, relevance is the average
	// of both, and either is enough to be found.
	if q.Matching != "" {
		qualifies := func(c *candidate) (bool, error) {
			if q.Where == nil {
				return true, nil
			}
			err := read(c)
			return err == nil && meets(q.Where, c.a), err
		}
		if found, err = v.match(found, q.Matching, qualifies); err != nil {
			return nil, 0, err
		}
		keep := found[:0]
		for _, c := range found {
			if near {
				c.score = (c.score + c.like) / 2
			}
			if c.score > 0 {
				keep = append(keep, c)
			}
		}
		found = keep
	}
	for _, c := range found {
		c.rank *= c.score
	}

	// 3. Set aside claims that cannot be relied on, counting those that qualify.
	usable := found[:0]
	for _, c := range found {
		state, err := v.reliance(c.id, c.h)
		if err != nil {
			return nil, 0, err
		}
		if q.All || state == Active || q.Stale && state == Stale {
			usable = append(usable, c)
			continue
		}
		if q.Where != nil {
			if err := read(c); err != nil {
				return nil, 0, err
			}
			if !meets(q.Where, c.a) {
				continue
			}
		}
		out.Hidden[state]++
	}
	slices.SortFunc(usable, before)

	// 4. Read the most promising first. A claim is settled when no unread claim
	// could come before it.
	var waiting ranked
	settled, last := 0, 0.0
	settle := func(next *candidate) {
		for len(waiting) > 0 && (next == nil || before(waiting[0], next) < 0) && (q.Limit <= 0 || settled < q.Limit) {
			c := heap.Pop(&waiting).(*candidate)
			a := c.a
			settled++
			last = c.rank
			if n := EstimateTokens(a); q.Budget > 0 && out.Tokens+n > q.Budget {
				out.OverBudget++
			} else {
				out.Tokens += n
				out.Claims = append(out.Claims, a)
			}
		}
	}
	for _, c := range usable {
		settle(c)
		if q.Limit > 0 && settled >= q.Limit {
			break
		}
		// Without a limit or conditions, a claim too big for the space left is
		// certain to be left out.
		if q.Budget > 0 && q.Limit <= 0 && q.Where == nil && out.Tokens+c.h.tokens > q.Budget {
			out.OverBudget++
			continue
		}
		if err := read(c); err != nil {
			return nil, 0, err
		}
		if meets(q.Where, c.a) {
			c.rank = c.score * c.a.Confidence
			heap.Push(&waiting, c)
		}
	}
	settle(nil)
	return out, last, nil
}

// reach lists the claims an index gives for a query, or reports that there is none.
func (v *View) reach(q aql.Recall) (ids []string, listed bool, err error) {
	words := q.Matching != "" && q.Near == nil && q.NearClaim == ""
	switch {
	case q.Subject != "":
		ids, err = v.about(q.Subject, q.Attribute)
		if err != nil || !words {
			break
		}
		// Both lists are short to read compared with the claims themselves.
		with, err := v.containing(q.Matching)
		if err != nil {
			return nil, false, err
		}
		ids = slices.DeleteFunc(ids, func(id string) bool {
			_, ok := slices.BinarySearchFunc(with, id, kv.CompareClaims)
			return !ok
		})
	case words:
		ids, err = v.containing(q.Matching)
	default:
		return nil, false, nil
	}
	return ids, true, err
}

// Reach describes how a RECALL finds claims, and counts those its index lists. The
// count is -1 if there is no index to use.
func (v *View) Reach(q aql.Recall) (how string, n int, err error) {
	switch {
	case q.Subject != "" && q.Attribute != "":
		how = "look up claims about " + aql.Name(q.Subject) + "." + aql.Name(q.Attribute)
	case q.Subject != "":
		how = "look up claims about " + aql.Name(q.Subject)
	case q.Matching != "" && q.Near == nil && q.NearClaim == "":
		how = "look up claims containing " + strings.Join(distinct(q.Matching), " or ")
	default:
		return "check the header of every claim", -1, nil
	}
	if q.Subject != "" && q.Matching != "" && q.Near == nil && q.NearClaim == "" {
		how += " that contain " + strings.Join(distinct(q.Matching), " or ")
	}
	ids, _, err := v.reach(q)
	return how, len(ids), err
}

// EstimateTokens approximates the claim's size in a prompt at four bytes per
// token, plus a fixed allowance for its labels. Real tokenizers differ.
func EstimateTokens(a *Assessment) int {
	n := len(a.String()) + len(a.Note) + len(a.Source) + len(a.Because)
	for _, e := range a.Evidence {
		n += len(e)
	}
	return (n+3)/4 + 15
}

// RouteApproximate names how an approximate RECALL finds claims.
const RouteApproximate = "claims: nearest groups of embeddings"

// Route names how a RECALL finds claims, for statistics.
func Route(q aql.Recall) string {
	near := q.Near != nil || q.NearClaim != ""
	name := "claims: "
	switch words := q.Matching != "" && !near; {
	case q.Subject != "" && words:
		name += "subject and word indexes"
	case q.Subject != "":
		name += "subject index"
	case words:
		name += "word index"
	default:
		name += "every header"
	}
	if near {
		name += ", then embeddings"
	}
	return name
}

type comparison struct {
	*router.Embeddings
	to []float32
}

// near prepares the embedding to compare claims with, if there is one.
func (v *View) near(q aql.Recall) (bool, *comparison, error) {
	if q.Near == nil && q.NearClaim == "" {
		return false, nil, nil
	}
	e, err := v.routes().Embeddings(v.tx)
	if err != nil {
		return false, nil, err
	}
	if q.Near != nil {
		to, err := e.Query(q.Near)
		return true, &comparison{e, to}, err
	}
	c, err := v.Current(q.NearClaim)
	if err != nil {
		return false, nil, err
	}
	to := e.Get(c.ID, c.text())
	if to == nil {
		return false, nil, fmt.Errorf("%s has no embedding; give it one with EMBED %s AS [...]", c.ID, c.ID)
	}
	return true, &comparison{e, to}, nil
}

// match scores claims by the share of the query's words they contain, and drops
// those with some of the words that do not qualify. Words that fewer of the
// matching claims contain count for more. Claims without any of the words score 0
// and are not checked, and do not affect the others.
func (v *View) match(in []*candidate, query string, qualifies func(*candidate) (bool, error)) ([]*candidate, error) {
	want := distinct(query)
	listed := make([]map[string]bool, len(want))
	exact := true
	for i, w := range want {
		ids, err := kv.Added(v.tx, kv.Words, wordKey(w))
		if err != nil {
			return nil, err
		}
		listed[i] = make(map[string]bool, len(ids))
		for _, id := range ids {
			listed[i][id] = true
		}
		exact = exact && len(w) <= maxWord
	}
	var out []*candidate
	has := map[*candidate][]int{}
	freq := make([]int, len(want))
	for _, c := range in {
		var text []string
		// The index covers every version, so it settles the matter only for claims
		// whose content has never differed.
		sure := exact && !c.h.rewritten
		if !sure {
			x, err := v.Current(c.id)
			if err != nil {
				return nil, err
			}
			text = distinct(x.searchable())
		}
		var ws []int
		for i, w := range want {
			ok := listed[i][c.id]
			if ok && !sure {
				_, ok = slices.BinarySearch(text, w)
			}
			if ok {
				ws = append(ws, i)
			}
		}
		if ws != nil {
			ok, err := qualifies(c)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			has[c] = ws
			for _, i := range ws {
				freq[i]++
			}
		}
		out = append(out, c)
	}
	sum := func(ws []int) (t float64) {
		for _, w := range ws {
			t += math.Log(1 + float64(len(has)+1)/float64(freq[w]+1))
		}
		return t
	}
	all := make([]int, len(want))
	for i := range all {
		all[i] = i
	}
	total := sum(all)
	for _, c := range out {
		c.score = 0
		if ws := has[c]; ws != nil {
			c.score = sum(ws) / total
		}
	}
	return out, nil
}
