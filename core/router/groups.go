package router

import (
	"cmp"
	"math"
	"math/rand"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sahil0017/aurex/internal/kv"
)

// Embeddings in memory can be sorted into groups of similar ones, so that a search
// that may miss some looks only in the groups most like what it wants. Like the
// embeddings, the groups are a copy: they are made by Load or when first asked for, and
// lost when the database is closed. No search waits for them. Until they are ready it
// compares every embedding, which takes a fraction of the time that making them does.

// GroupFrom is how many embeddings there must be before a router groups them. Fewer are
// quick to compare one by one.
const GroupFrom = 10_000

const (
	groupTail   = 256 // entries that may wait to be put in a group; those waiting are all compared
	groupRounds = 4   // of improving the centres
	groupSample = 20  // entries for each group that the centres are worked out from
)

// groups is never changed once others can see it, except that entries are added beyond
// the lengths they see.
type groups struct {
	centers [][]float32
	members [][]int32 // entries of vectors.all, by group
	done    int       // entries that are in a group; those after are not
	made    int       // entries there were when the centres were worked out
}

type grouping struct {
	making sync.Mutex // held while making groups or adding to them
	now    atomic.Pointer[groups]
}

// closest returns the group whose centre is most like v.
func closest(centers [][]float32, v []float32) int {
	best, most := 0, math.Inf(-1)
	for i, c := range centers {
		if s := Similarity(c, v); s > most {
			best, most = i, s
		}
	}
	return best
}

// assign finds the group of each entry. It leaves a quarter of the processors to
// others, as it runs while they search and write.
func assign(centers [][]float32, all []vector) []int32 {
	out := make([]int32, len(all))
	workers := max(1, runtime.GOMAXPROCS(0)*3/4)
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for {
				end := int(next.Add(64))
				for i := end - 64; i < min(end, len(all)); i++ {
					out[i] = int32(closest(centers, all[i].unit))
				}
				if end >= len(all) {
					return
				}
			}
		})
	}
	wg.Wait()
	return out
}

func makeGroups(all []vector) *groups {
	n := max(1, int(2*math.Sqrt(float64(len(all)))))
	r := rand.New(rand.NewSource(1))
	order := r.Perm(len(all))
	sample := make([]vector, min(len(all), groupSample*n))
	for i := range sample {
		sample[i] = all[order[i]]
	}
	centers := make([][]float32, n)
	for i := range centers {
		centers[i] = sample[i%len(sample)].unit
	}
	for range groupRounds {
		sums := make([][]float32, n)
		for i, g := range assign(centers, sample) {
			if sums[g] == nil {
				sums[g] = make([]float32, len(sample[i].unit))
			}
			for j, x := range sample[i].unit {
				sums[g][j] += x
			}
		}
		for i, s := range sums {
			if s == nil {
				continue // an empty group keeps its centre
			}
			if u, err := unit(s); err == nil {
				centers[i] = u
			}
		}
	}
	g := &groups{centers: centers, members: make([][]int32, n), made: len(all)}
	return g.with(all)
}

// with returns the groups with the entries that were in none added.
func (g *groups) with(all []vector) *groups {
	out := *g
	out.members = slices.Clone(g.members)
	for i, at := range assign(g.centers, all[g.done:]) {
		out.members[at] = append(out.members[at], int32(g.done+i))
	}
	out.done = len(all)
	return &out
}

// groups returns the groups there are now, or nil. If they lack many entries, or there are
// none, it has that put right in the background.
func (m *vectors) groups(all []vector) *groups {
	g := m.grouped.now.Load()
	if g != nil && len(all)-g.done <= groupTail && len(all) < 2*g.made {
		return g
	}
	if !m.grouped.making.TryLock() {
		return g // already being done
	}
	go func() {
		defer m.grouped.making.Unlock()
		if g := m.grouped.now.Load(); g == nil || len(all) >= 2*g.made {
			m.grouped.now.Store(makeGroups(all))
		} else if len(all) > g.done {
			m.grouped.now.Store(g.with(all))
		}
	}()
	return g
}

// Grouped is how many embeddings are in groups.
func (r *Router) Grouped() int {
	r.fill.Lock()
	defer r.fill.Unlock()
	if g := r.vectors.grouped.now.Load(); g != nil {
		return g.done
	}
	return 0
}

// WaitForGroups returns once no groups are being made, for tests.
func (r *Router) WaitForGroups() {
	r.fill.Lock()
	m := r.vectors
	r.fill.Unlock()
	m.grouped.making.Lock()
	defer m.grouped.making.Unlock()
}

// InMemory is how many embeddings are held in memory for this transaction to use.
func (e *Embeddings) InMemory() int {
	if e.m == nil {
		return 0
	}
	e.r.mu.Lock()
	defer e.r.mu.Unlock()
	return len(e.m.all)
}

// Like is a claim, and how much one of its embeddings is like another.
type Like struct {
	ID   string
	Like float64
}

// Nearest looks through at least this many embeddings, those in the groups most like the
// one given first, and returns the claims they belong to, most alike first. A claim may be
// listed more than once, for embeddings of its other texts. It also returns how many
// embeddings it compared and how many there are. ok is false if there are no groups yet.
func (e *Embeddings) Nearest(to []float32, look int) (found []Like, compared, of int, ok bool) {
	if e.m == nil {
		return nil, 0, 0, false
	}
	e.r.mu.Lock()
	all := e.m.all
	e.r.mu.Unlock()
	if len(all) < e.r.GroupFrom || len(all) == 0 {
		return nil, 0, 0, false
	}
	g := e.m.groups(all)
	if g == nil {
		return nil, 0, 0, false
	}
	compare := func(i int) {
		if x := &all[i]; x.seq <= e.until {
			compared++
			if s := Similarity(to, x.unit); s > 0 {
				found = append(found, Like{x.id, s})
			}
		}
	}
	for at, v := range e.extra {
		compared++
		if s := Similarity(to, v); s > 0 {
			found = append(found, Like{at.id, s})
		}
	}
	for i := g.done; i < len(all); i++ {
		compare(i)
	}
	type center struct {
		group int
		like  float64
	}
	order := make([]center, len(g.centers))
	for i, c := range g.centers {
		order[i] = center{i, Similarity(to, c)}
	}
	slices.SortFunc(order, func(a, b center) int { return cmp.Compare(b.like, a.like) })
	looked := 0
	for _, c := range order {
		if looked >= look {
			break
		}
		for _, i := range g.members[c.group] {
			if int(i) < len(all) { // others may have added newer ones
				compare(int(i))
				looked++
			}
		}
	}
	slices.SortFunc(found, func(a, b Like) int { return cmp.Or(cmp.Compare(b.Like, a.Like), kv.CompareClaims(a.ID, b.ID)) })
	return found, compared, len(all) + len(e.extra), true
}
