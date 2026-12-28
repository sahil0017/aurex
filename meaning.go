package aurex

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sahil0017/aurex/cognitive"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/model"
	"github.com/sahil0017/aurex/query/aql"
)

// meaning gives claims their embeddings, using the model the database names. It works in
// the background, and never talks to the model inside a transaction.
type meaning struct {
	db   *DB
	on   atomic.Bool   // there is a model
	wake chan struct{} // holds one when there may be work
	stop context.CancelFunc
	done chan struct{}

	work    sync.Mutex // held while giving claims embeddings
	mu      sync.Mutex
	problem string // why the last attempt failed, or empty
	asked   map[question][]float32
}

type question struct {
	model model.Model
	text  string
}

const (
	firstRetry = time.Second
	lastRetry  = time.Minute
	// catchUp is how long a search waits for claims that have no embedding yet.
	catchUp = 5 * time.Second
	// maxAsked is how many questions are remembered with their embeddings.
	maxAsked = 1000
)

func newMeaning(db *DB) *meaning {
	ctx, stop := context.WithCancel(context.Background())
	m := &meaning{db: db, wake: make(chan struct{}, 1), stop: stop, done: make(chan struct{})}
	go m.run(ctx)
	return m
}

func (m *meaning) close() {
	m.stop()
	<-m.done
}

// load finds out whether there is a model, after opening or when that has changed.
func (m *meaning) load() error {
	return m.db.eng.View(func(tx *engine.Tx) error {
		is, err := cognitive.Model(tx)
		if err == nil {
			m.on.Store(is != nil)
			m.nudge()
		}
		return err
	})
}

// nudge says that claims may have been written.
func (m *meaning) nudge() {
	if m.on.Load() && !m.db.follows() { // a copy gets the embeddings of the original
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}
}

func (m *meaning) run(ctx context.Context) {
	defer close(m.done)
	retry := firstRetry
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		}
		if m.embedWaiting(ctx) == nil {
			retry = firstRetry
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
			retry = min(2*retry, lastRetry)
			m.nudge()
		}
	}
}

// embedWaiting gives every waiting text an embedding.
func (m *meaning) embedWaiting(ctx context.Context) error {
	if m.db.follows() {
		return nil
	}
	m.work.Lock()
	defer m.work.Unlock()
	for {
		more, err := m.embedSome(ctx)
		if ctx.Err() != nil {
			return ctx.Err() // which says nothing about the model
		}
		m.mu.Lock()
		if m.problem = ""; err != nil {
			m.problem = err.Error()
		}
		m.mu.Unlock()
		if err != nil || !more {
			return err
		}
	}
}

func (m *meaning) embedSome(ctx context.Context) (more bool, err error) {
	var use *model.Model
	var all []cognitive.Waiting
	err = m.db.eng.View(func(tx *engine.Tx) (err error) {
		if use, err = cognitive.Model(tx); err != nil || use == nil {
			return err
		}
		all, err = cognitive.Unembedded(tx, model.Batch)
		return err
	})
	if err != nil || len(all) == 0 {
		return false, err
	}
	out := make([][]float32, len(all))
	var texts []string
	var at []int
	for i, w := range all {
		if w.Text != "" {
			texts, at = append(texts, w.Text), append(at, i)
		}
	}
	if len(texts) > 0 {
		es, err := embedEach(ctx, *use, texts)
		if err != nil {
			return false, err
		}
		for i, e := range es {
			out[at[i]] = e
		}
	}
	return true, m.db.writes.update(func(tx *engine.Tx) error {
		return cognitive.StoreEmbeddings(tx, *use, all, out, m.db.now())
	})
}

// embedEach returns an embedding for each text, or nil for one that the model refuses while
// it takes others, which would otherwise be sent for ever and hold up the rest.
func embedEach(ctx context.Context, use model.Model, texts []string) ([][]float32, error) {
	var bad *model.Refused
	es, err := use.Embed(ctx, false, texts...)
	if !errors.As(err, &bad) {
		return es, err
	}
	if _, err := use.Embed(ctx, false, probe); err != nil {
		return nil, err
	}
	es = make([][]float32, len(texts))
	for i, t := range texts {
		e, err := use.Embed(ctx, false, t)
		if err == nil {
			es[i] = e[0]
		} else if !errors.As(err, &bad) {
			return nil, err
		}
	}
	return es, nil
}

// probe is a text that any model takes.
const probe = "a test"

// find turns the text a search is near to into an embedding. Claims written just before
// get theirs first, so that they can be found, if that does not take too long.
func (m *meaning) find(ctx context.Context, q *aql.Recall) error {
	if q.NearText == "" {
		return nil
	}
	var use *model.Model
	err := m.db.eng.View(func(tx *engine.Tx) (err error) { use, err = cognitive.Model(tx); return err })
	if err != nil {
		return err
	}
	if use == nil {
		return errors.New(`NEAR with text needs a model; choose one with EMBED WITH "all-minilm", or give an embedding`)
	}
	key := question{*use, q.NearText}
	m.mu.Lock()
	v := m.asked[key]
	m.mu.Unlock()
	if v == nil {
		es, err := use.Embed(ctx, true, q.NearText)
		if err != nil {
			if ctx.Err() != nil {
				return engine.ErrStopped
			}
			return err
		}
		v = es[0]
		m.mu.Lock()
		if m.asked == nil || len(m.asked) >= maxAsked {
			m.asked = map[question][]float32{}
		}
		m.asked[key] = v
		m.mu.Unlock()
	}
	q.Near = v
	soon, cancel := context.WithTimeout(ctx, catchUp)
	defer cancel()
	_ = m.embedWaiting(soon) // the answer says how many could not be compared
	if ctx.Err() != nil {
		return engine.ErrStopped
	}
	return nil
}

// choose checks that a model works before it is made the database's.
func (m *meaning) choose(ctx context.Context, st *aql.EmbedWith) error {
	if st.Model == "" {
		return nil
	}
	at, err := model.CheckAddress(st.At)
	if err != nil {
		return err
	}
	st.At = at
	use := model.Model{Name: st.Model, At: at}
	if err := m.db.eng.View(func(tx *engine.Tx) error { return cognitive.CheckModel(tx, use, st.Again) }); err != nil {
		return err
	}
	_, err = use.Embed(ctx, false, probe)
	return err
}

func (s *Session) embedWith(tx *engine.Tx, st aql.EmbedWith) (*Result, error) {
	if st.Model == "" {
		return say("claims are no longer given embeddings; those they have stay"), cognitive.UnsetModel(tx)
	}
	n, err := cognitive.SetModel(tx, model.Model{Name: st.Model, At: st.At}, st.Again)
	if err != nil {
		return nil, err
	}
	r := say("claims get their embeddings from %s at %s", aql.Name(st.Model), st.At)
	if n > 0 {
		r.note("%s waiting for one; INSPECT MODEL shows how many are left", plural(n, "text"))
	}
	return r, nil
}

func (s *Session) inspectModel(tx *engine.Tx) (*Result, error) {
	use, err := cognitive.Model(tx)
	if err != nil {
		return nil, err
	}
	if use == nil {
		return say(`no model is used; choose one with EMBED WITH "all-minilm"`), nil
	}
	n, err := cognitive.CountUnembedded(tx)
	if err != nil {
		return nil, err
	}
	m := s.db.meaning
	m.mu.Lock()
	defer m.mu.Unlock()
	r := &Result{Columns: []string{"model", "address", "waiting", "problem"}}
	r.row(use.Name, use.At, n, m.problem)
	return r, nil
}
