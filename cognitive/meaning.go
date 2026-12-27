package cognitive

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/router"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/internal/model"
)

// A database can name a model that turns text into embeddings. Claims written from then
// on are listed as waiting, in the same transaction, and get their embeddings soon after,
// outside of it, so that nothing waits for the model. The list outlives crashes, and
// times when the model cannot be reached.

const modelKey = "embedding model"

// noModel is noted by a transaction that found none.
const noModel = "no embedding model"

var models kv.Cache[model.Model]

// Model returns the model in use, or nil.
func Model(tx *engine.Tx) (*model.Model, error) {
	return models.Get(tx, kv.Meta, modelKey, func(b []byte) (*model.Model, error) {
		var m model.Model
		return &m, json.Unmarshal(b, &m)
	})
}

// CheckModel returns an error if a new model would leave embeddings that cannot be
// compared with its own.
func CheckModel(tx *engine.Tx, m model.Model, again bool) error {
	old, err := Model(tx)
	if err != nil || again || old != nil && old.Name == m.Name {
		return err
	}
	some, err := router.HasVectors(tx)
	if err == nil && some {
		from := "that were given with claims"
		if old != nil {
			from = "from " + old.Name
		}
		err = fmt.Errorf("the database has embeddings %s, which cannot be compared with those from %s; to replace them all, use EMBED AGAIN WITH", from, m.Name)
	}
	return err
}

// SetModel chooses the model, and lists every text without an embedding as waiting. It
// returns how many wait. With again, all embeddings are removed first.
func SetModel(tx *engine.Tx, m model.Model, again bool) (int, error) {
	if err := CheckModel(tx, m, again); err != nil {
		return 0, err
	}
	if again {
		if err := router.ClearVectors(tx); err != nil {
			return 0, err
		}
	}
	if err := forgetWaiting(tx); err != nil {
		return 0, err
	}
	type content struct {
		id   string
		text uint64
	}
	has := map[content]bool{}
	err := router.EachVector(tx, func(id string, text uint64) { has[content{id, text}] = true })
	if err != nil {
		return 0, err
	}
	n := 0
	err = kv.Scan(tx, kv.Claims, "", func(_ string, v Version) error {
		if at := (content{v.ID, v.text()}); v.Seq == v.text() && !has[at] {
			has[at] = true
			n++
			return kv.List(tx, kv.Unembedded, kv.VersionKey(v.ID, v.Branch, v.Seq))
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	delete(tx.Memo, noModel)
	return n, kv.Put(tx, kv.Meta, modelKey, m)
}

// UnsetModel stops using a model. The embeddings it made stay.
func UnsetModel(tx *engine.Tx) error {
	if err := forgetWaiting(tx); err != nil {
		return err
	}
	return remove(tx, kv.Meta, modelKey)
}

func forgetWaiting(tx *engine.Tx) error {
	if err := tx.DropCollection(kv.Unembedded); err != nil {
		return err
	}
	_, err := tx.CreateCollection(kv.Unembedded)
	return err
}

func remove(tx *engine.Tx, coll, key string) error {
	c, err := tx.Collection(coll)
	if err != nil {
		return err
	}
	if err := c.Delete([]byte(key)); !errors.Is(err, engine.ErrNotFound) {
		return err
	}
	return nil
}

// awaitEmbedding lists a version that has new text as waiting, if there is a model.
func (w *Writer) awaitEmbedding(v *Version) error {
	if w.tx.Memo[noModel] != nil {
		return nil
	}
	m, err := Model(w.tx)
	if err != nil {
		return err
	}
	if m == nil {
		memo(w.tx, noModel, true)
		return nil
	}
	return kv.List(w.tx, kv.Unembedded, kv.VersionKey(v.ID, v.Branch, v.Seq))
}

// embeddedOtherwise takes a text off the list once it was given an embedding.
func (w *Writer) embeddedOtherwise(v *Version) error {
	if m, err := Model(w.tx); err != nil || m == nil {
		return err
	}
	for _, b := range w.chain {
		if err := remove(w.tx, kv.Unembedded, kv.VersionKey(v.ID, b.branch, v.text())); err != nil {
			return err
		}
	}
	return nil
}

// Waiting is a text without an embedding.
type Waiting struct {
	key, id string
	text    uint64
	Text    string // to embed, or empty if it is not needed any more
}

// Unembedded returns up to n texts that wait for the model.
func Unembedded(tx *engine.Tx, n int) (out []Waiting, err error) {
	err = kv.ScanKeys(tx, kv.Unembedded, "", func(k, _ []byte) error {
		if out = append(out, Waiting{key: string(k)}); len(out) == n {
			return engine.ErrStop
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		w := &out[i]
		id, rest, _ := strings.Cut(w.key, "\x00")
		branch, last, _ := strings.Cut(rest, "\x00")
		seq, err := kv.VersionSeq(last)
		if err != nil {
			return nil, fmt.Errorf("%w: waiting embedding", engine.ErrCorrupt)
		}
		v, ok, err := getVersion(tx, id, branch, seq)
		if err != nil {
			return nil, err
		}
		if w.id, w.text = id, seq; ok && v.text() == seq {
			w.Text = v.meaning()
		}
	}
	return out, nil
}

// CountUnembedded returns how many texts wait.
func CountUnembedded(tx *engine.Tx) (n int, err error) {
	err = kv.ScanKeys(tx, kv.Unembedded, "", func(_, _ []byte) error { n++; return nil })
	return n, err
}

// StoreEmbeddings saves what the model made of some texts, unless the model was changed
// or a text given another embedding meanwhile. A nil embedding only ends the wait.
func StoreEmbeddings(tx *engine.Tx, m model.Model, ws []Waiting, es [][]float32, now time.Time) error {
	if is, err := Model(tx); err != nil || is == nil || is.Name != m.Name {
		return err
	}
	c, err := tx.Collection(kv.Unembedded)
	if err != nil {
		return err
	}
	for i, w := range ws {
		if err := c.Delete([]byte(w.key)); errors.Is(err, engine.ErrNotFound) {
			continue
		} else if err != nil {
			return err
		}
		if es[i] == nil {
			continue
		}
		s, err := kv.Next(tx, now)
		if err != nil {
			return err
		}
		if err := router.PutVector(tx, s.Seq, w.id, w.text, es[i]); err != nil {
			return err
		}
	}
	return nil
}

// meaning is a claim's text as a model reads it.
func (v *Version) meaning() string {
	value, ok := v.Value.V.(string)
	if !ok {
		value = v.Value.String()
	}
	about := strings.ReplaceAll(v.Subject+" "+v.Attribute, "_", " ") + ": "
	if v.Kind == Decision {
		about = "decision: "
	}
	out := about + value
	for _, more := range append([]string{v.Note}, v.Evidence...) {
		if more != "" {
			out += ". " + more
		}
	}
	return out
}
