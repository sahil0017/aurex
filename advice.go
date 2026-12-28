package aurex

import (
	"cmp"
	"slices"
	"sync"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/record"
)

// advice remembers, since the database was opened, the reads that passed over many
// records to keep a few, by the index that would have saved it.
type advice struct {
	mu    sync.Mutex
	needs map[string]*need
}

type need struct {
	index             string
	times, read, kept int
}

func (a *advice) note(index string, read, kept int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := a.needs[index]
	if n == nil {
		if len(a.needs) >= 200 {
			return
		}
		if a.needs == nil {
			a.needs = map[string]*need{}
		}
		n = &need{index: index}
		a.needs[index] = n
	}
	n.times, n.read, n.kept = n.times+1, n.read+read, n.kept+kept
}

// list gives the indexes worth making, those that save the most first.
func (a *advice) list(tx *engine.Tx) (*Result, error) {
	a.mu.Lock()
	var all []need
	for _, n := range a.needs {
		all = append(all, *n)
	}
	a.mu.Unlock()

	type wanted struct {
		need
		x aql.CreateIndex
	}
	var out []wanted
	for _, n := range all {
		sts, err := aql.Parse(n.index)
		if err != nil {
			return nil, err
		}
		x := sts[0].(aql.CreateIndex)
		if ok, err := record.StillUseful(tx, x); err != nil {
			return nil, err
		} else if ok {
			out = append(out, wanted{n, x})
		}
	}
	// An index on more fields also serves those who need only the first of them.
	slices.SortFunc(out, func(a, b wanted) int {
		return cmp.Or(cmp.Compare(len(b.x.Fields), len(a.x.Fields)), cmp.Compare(a.index, b.index))
	})
	var kept []wanted
	for _, w := range out {
		i := slices.IndexFunc(kept, func(k wanted) bool {
			return k.x.Collection == w.x.Collection && slices.Equal(k.x.Fields[:len(w.x.Fields)], w.x.Fields)
		})
		if i < 0 {
			kept = append(kept, w)
			continue
		}
		k := &kept[i]
		k.times, k.read, k.kept = k.times+w.times, k.read+w.read, k.kept+w.kept
	}
	slices.SortStableFunc(kept, func(a, b wanted) int { return cmp.Compare(b.read-b.kept, a.read-a.kept) })
	r := &Result{Columns: []string{"index", "reads", "records read", "records kept"}}
	for _, w := range kept {
		r.row(w.index, w.times, w.read, w.kept)
	}
	if len(kept) == 0 {
		r.Message = "no index is missed by what has run since the database was opened"
	}
	return r, nil
}
