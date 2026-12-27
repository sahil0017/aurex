package cognitive

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// prunedKey holds the time before which history was given up.
const prunedKey = "history from"

// Pruned returns the time before which history was given up, or nil.
func Pruned(tx *engine.Tx) (*time.Time, error) {
	t, ok, err := kv.Get[time.Time](tx, kv.Meta, prunedKey)
	if !ok {
		return nil, err
	}
	return &t, nil
}

// remembers returns an error if knowledge at a time can no longer be told.
func (v *View) remembers(at time.Time) error {
	from, err := Pruned(v.tx)
	if err == nil && from != nil && at.Before(*from) {
		err = fmt.Errorf("history from before %s was pruned", from.Format(time.RFC3339))
	}
	return err
}

// Prune removes versions of claims that had been replaced by a time, and returns how
// many, and of how many claims. No answer changes, except that knowledge can no longer be
// recalled as of an earlier time, and that HISTORY is shorter. Each claim keeps its first
// version, which says who made it and when.
func Prune(tx *engine.Tx, at, now time.Time) (versions, claims int, err error) {
	if at.After(now) {
		return 0, 0, errors.New("history can only be pruned up to now")
	}
	if from, err := Pruned(tx); err != nil {
		return 0, 0, err
	} else if from != nil && !at.After(*from) {
		return 0, 0, nil
	}
	// Each branch sees its own versions, and those of the branches it came from up to
	// where it forked. Closed branches can still be read, so they count too.
	limits := map[string][]uint64{}
	all, err := Branches(tx)
	if err != nil {
		return 0, 0, err
	}
	for _, b := range all {
		v, err := viewAt(tx, b.Name, math.MaxUint64, now)
		if err != nil {
			return 0, 0, err
		}
		for _, c := range v.chain {
			if !slices.Contains(limits[c.branch], c.seq) {
				limits[c.branch] = append(limits[c.branch], c.seq)
			}
		}
	}

	type version struct {
		key, branch string
		seq, text   uint64
		old, keep   bool
	}
	type content struct {
		id   string
		text uint64
	}
	var gone []string
	used := map[content]bool{} // texts still in use, of claims that lose any version
	lost := map[string]bool{}  // those claims
	var id string
	var vs []version
	flush := func() {
		if len(vs) < 2 {
			return
		}
		slices.SortFunc(vs, func(a, b version) int {
			if a.seq < b.seq {
				return -1
			}
			return 1
		})
		// The first also shows that a revised claim once said something else, which readers
		// of the word index must know, since no claim ever returns to its first content.
		vs[0].keep = true
		for branch, seqs := range limits {
			for _, limit := range seqs {
				last := -1
				for i := range vs {
					if vs[i].branch == branch && vs[i].seq <= limit && vs[i].old {
						last = i
					}
				}
				if last >= 0 {
					vs[last].keep = true
				}
			}
		}
		texts := map[uint64]bool{}
		for i := range vs {
			if vs[i].keep = vs[i].keep || !vs[i].old; vs[i].keep {
				texts[vs[i].text] = true
			}
		}
		for i := range vs {
			// Where a text was written says who may give it another embedding.
			if vs[i].keep || texts[vs[i].seq] {
				used[content{id, vs[i].text}] = true
				continue
			}
			gone = append(gone, vs[i].key)
			lost[id] = true
		}
	}
	err = kv.ScanBytes(tx, kv.Headers, "", func(k string, b []byte) error {
		this, rest, _ := strings.Cut(k, "\x00")
		branch, last, ok := strings.Cut(rest, "\x00")
		seq, bad := kv.VersionSeq(last)
		if !ok || bad != nil {
			return fmt.Errorf("%w: claim header key", engine.ErrCorrupt)
		}
		h, err := parseHeader(b)
		if err != nil {
			return err
		}
		if this != id {
			flush()
			id, vs = this, vs[:0]
		}
		vs = append(vs, version{key: k, branch: branch, seq: seq, text: h.text, old: !h.at.After(at)})
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	flush()

	headers, err := tx.Collection(kv.Headers)
	if err != nil {
		return 0, 0, err
	}
	stored, err := tx.Collection(kv.Claims)
	if err != nil {
		return 0, 0, err
	}
	for _, k := range gone {
		if err := headers.Delete([]byte(k)); err != nil {
			return 0, 0, err
		}
		err := stored.Delete([]byte(k))
		if errors.Is(err, engine.ErrNotFound) { // written by an earlier AUREX
			i := strings.LastIndexByte(k, 0) + 1
			seq, _ := kv.VersionSeq(k[i:])
			err = stored.Delete([]byte(k[:i] + kv.Seq(seq)))
		}
		if err != nil {
			return 0, 0, fmt.Errorf("version %s: %w", aql.Name(strings.ReplaceAll(k, "\x00", " ")), err)
		}
	}
	err = router.DropVectors(tx, func(id string, text uint64) bool { return lost[id] && !used[content{id, text}] })
	if err != nil {
		return 0, 0, err
	}
	return len(gone), len(lost), kv.Put(tx, kv.Meta, prunedKey, at.UTC())
}
