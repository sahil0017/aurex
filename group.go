package aurex

import (
	"errors"
	"sync"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
)

// maxGroup limits how many statements share one commit.
const maxGroup = 128

// group commits statements from concurrent sessions together, so that they share
// one disk sync. Statements that arrive during a commit form the next group;
// nothing waits for company, so a lone session is not slowed down.
//
// It is used in place of engine.DB.Batch, whose leader keeps working until no
// calls are waiting and so may never return under steady load.
type group struct {
	eng     *engine.DB
	numbers *kv.Counter
	lead    chan struct{} // holds a token while someone is committing
	mu      sync.Mutex
	waiting []*call
	commits int                    // attempts, for tests
	last    func(*engine.Tx) error // called before each commit, if set
}

type call struct {
	fn       func(*engine.Tx) error
	err      error
	panicked any
	done     chan struct{}
}

func newGroup(e *engine.DB, n *kv.Counter) *group {
	return &group{eng: e, numbers: n, lead: make(chan struct{}, 1)}
}

// update runs fn in a write transaction and returns once it is durable. fn may
// run more than once, and on another caller's goroutine, so each run must start
// by discarding the effects of the last.
func (g *group) update(fn func(*engine.Tx) error) error {
	c := &call{fn: fn, done: make(chan struct{})}
	g.mu.Lock()
	g.waiting = append(g.waiting, c)
	g.mu.Unlock()
	select {
	case <-c.done:
	case g.lead <- struct{}{}:
		// The queue is first in, first out, so this reaches c in a bounded number
		// of commits, and then someone still waiting takes over.
		for !c.finished() {
			g.commit(g.take())
		}
		<-g.lead
	}
	if c.panicked != nil {
		panic(c.panicked)
	}
	return c.err
}

func (c *call) finished() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *call) finish(err error) {
	c.err = err
	close(c.done)
}

func (g *group) take() []*call {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := min(len(g.waiting), maxGroup)
	cs := append([]*call(nil), g.waiting[:n]...)
	g.waiting = append([]*call(nil), g.waiting[n:]...)
	return cs
}

// commit finishes every call. One that fails is taken out and the rest are run
// again without it, because its partial changes must not be saved. It then runs
// alone, so that its error does not depend on changes that were rolled back.
func (g *group) commit(cs []*call) {
	var alone []*call
	for len(cs) > 0 {
		bad, err := g.try(cs)
		if bad < 0 || len(cs) == 1 {
			for _, c := range cs {
				c.finish(err)
			}
			break
		}
		alone = append(alone, cs[bad])
		cs = append(cs[:bad:bad], cs[bad+1:]...)
	}
	for _, c := range alone {
		_, err := g.try([]*call{c})
		c.finish(err)
	}
}

// try runs the calls in one transaction. If a call failed, bad is its index;
// otherwise bad is -1 and err is the outcome of the commit.
func (g *group) try(cs []*call) (bad int, err error) {
	g.commits++
	bad = -1
	err = g.eng.Update(func(tx *engine.Tx) error {
		g.numbers.Serve(tx, false)
		for i, c := range cs {
			if err := c.run(tx); err != nil {
				bad = i
				return err
			}
		}
		if g.last != nil {
			return g.last(tx)
		}
		return nil
	})
	return bad, err
}

// run turns a panic into an error, to be raised again by the caller it belongs to.
func (c *call) run(tx *engine.Tx) (err error) {
	c.panicked = nil
	defer func() {
		if p := recover(); p != nil {
			c.panicked, err = p, errors.New("panic")
		}
	}()
	return c.fn(tx)
}
