package agent

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// States of a task. Those from Done on are final, though RETRY TASK can undo the last two.
const (
	Assigned  = "assigned"
	Running   = "running"
	Done      = "done"
	Gone      = "failed" // Failed is of an action
	Cancelled = "cancelled"
)

// Task is work that outlives the process doing it. Epoch counts how many times
// it has been taken up; only the latest holder may report progress.
type Task struct {
	ID, Title, Agent string // Agent is empty if anyone may take it
	State            string
	Epoch            uint64
	Checkpoint       string
	Result           string    // or why it failed or was cancelled
	At               time.Time // last change
	Plan
	stored string // its key in the queue, as stored
}

// Plan is when a task is to be done. A database in which a task has one, or in which
// tasks are taken from the queue, has the collection kv.Queue and format 4, since an
// earlier AUREX would forget the plan and leave the queue out of date.
type Plan struct {
	Pool     bool          `json:",omitempty"` // for anyone; Agent is who has it
	Priority int           `json:",omitempty"` // more is sooner
	After    []string      `json:",omitempty"`
	Start    time.Time     `json:",omitzero"`
	Due      time.Time     `json:",omitzero"`
	Lease    time.Duration `json:",omitempty"` // how long a holder may be silent
	Until    time.Time     `json:",omitzero"`  // when the present lease ends
	Every    time.Duration `json:",omitempty"`
	Tries    int           `json:",omitempty"` // 1 more than its retries, or 0 if not given
	Failures int           `json:",omitempty"`
}

const (
	usualTries = 4
	firstPause = 10 * time.Second
	longPause  = time.Hour
)

func (t *Task) over() bool { return t.State != Assigned && t.State != Running }

func (t *Task) who() string {
	if t.Agent == "" {
		return "anyone"
	}
	return aql.Name(t.Agent)
}

func (t *Task) tries() int {
	if t.Tries == 0 {
		return usualTries
	}
	return t.Tries
}

func (t *Task) renew(now time.Time) {
	if t.Lease > 0 {
		t.Until = now.UTC().Add(t.Lease)
	}
}

// lapsed reports whether whoever holds a task has been silent for too long.
func (t *Task) lapsed(now time.Time) bool {
	return t.State == Running && t.Lease > 0 && now.After(t.Until)
}

// queued is the key by which NEXT TASK finds a task: first those of its agent, then by
// priority, by when it is due, and by age.
func (t *Task) queued() string {
	if t.over() {
		return ""
	}
	who, due := t.Agent, uint64(math.MaxUint64)
	if t.Pool {
		who = ""
	}
	if !t.Due.IsZero() {
		due = uint64(max(0, t.Due.Unix()))
	}
	n, _ := strconv.ParseUint(t.ID[1:], 10, 64)
	return kv.Key(who, fmt.Sprintf("%04d", aql.MaxPriority-t.Priority), kv.Seq(due), kv.Seq(n))
}

func getTask(tx *engine.Tx, id string) (Task, error) {
	t, ok, err := kv.Get[Task](tx, kv.Tasks, id)
	if err == nil && !ok {
		err = fmt.Errorf("task %s does not exist", id)
	}
	if err == nil {
		t.stored = t.queued()
	}
	return t, err
}

func (t *Task) put(tx *engine.Tx) error {
	if key := t.queued(); key != t.stored {
		if on, err := Queued(tx); err != nil {
			return err
		} else if on {
			if t.stored != "" {
				if err := kv.Delete(tx, kv.Queue, t.stored); err != nil {
					return err
				}
			}
			if key != "" {
				if err := kv.PutBytes(tx, kv.Queue, key, nil); err != nil {
					return err
				}
			}
		}
		t.stored = key
	}
	return kv.Put(tx, kv.Tasks, t.ID, t)
}

// Queued reports whether tasks have ever been planned in a database.
func Queued(tx *engine.Tx) (bool, error) {
	_, err := tx.Collection(kv.Queue)
	if errors.Is(err, engine.ErrNoCollection) {
		return false, nil
	}
	return err == nil, err
}

// Queue prepares a database for planned tasks. fresh is true if it was not before.
func Queue(tx *engine.Tx) (fresh bool, err error) {
	if on, err := Queued(tx); on || err != nil {
		return false, err
	}
	ts, err := Tasks(tx)
	if err != nil {
		return false, err
	}
	if _, err := tx.CreateCollection(kv.Queue); err != nil {
		return false, err
	}
	for _, t := range ts {
		if key := t.queued(); key != "" {
			if err := kv.PutBytes(tx, kv.Queue, key, nil); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

// Planned reports whether a new task needs Queue.
func Planned(q aql.Assign) bool {
	p := q.TaskPlan
	return q.Agent == "" || p.Priority != nil || p.After != nil || p.Start != nil || p.Due != nil || p.Lease != nil || p.Every != nil || p.Retries != nil
}

func (t *Task) plan(tx *engine.Tx, p aql.TaskPlan, now time.Time) error {
	if p.Priority != nil {
		t.Priority = *p.Priority
	}
	if p.After != nil {
		for _, id := range p.After {
			if err := t.follows(tx, id, map[string]bool{}); err != nil {
				return err
			}
		}
		t.After = p.After
	}
	if p.Start != nil {
		t.Start = p.Start.UTC()
	}
	if p.Due != nil {
		t.Due = p.Due.UTC()
	}
	if p.Lease != nil {
		t.Lease, t.Until = *p.Lease, time.Time{}
		if t.State == Running {
			t.renew(now)
		}
	}
	if p.Every != nil {
		t.Every = *p.Every
	}
	if p.Retries != nil {
		t.Tries = *p.Retries + 1
	}
	return nil
}

// follows checks that a task can come after another, which must exist and not itself
// wait for the first.
func (t *Task) follows(tx *engine.Tx, id string, seen map[string]bool) error {
	if id == t.ID {
		return fmt.Errorf("%s cannot come after itself, not even through other tasks", id)
	}
	if seen[id] {
		return nil
	}
	seen[id] = true
	d, err := getTask(tx, id)
	if err != nil || t.ID == "" { // nothing can yet wait for a new one
		return err
	}
	for _, x := range d.After {
		if err := t.follows(tx, x, seen); err != nil {
			return err
		}
	}
	return nil
}

func (t *Task) create(tx *engine.Tx, by string, now time.Time) error {
	s, err := kv.Next(tx, now)
	if err != nil {
		return err
	}
	name, err := kv.Name(tx, s)
	if err != nil {
		return err
	}
	t.ID, t.State, t.At = fmt.Sprintf("t%d", name), Assigned, s.At
	if err := t.put(tx); err != nil {
		return err
	}
	return note(tx, t.ID, by, "assigned to "+t.who(), t.Title, now)
}

// Assign creates a task.
func Assign(tx *engine.Tx, q aql.Assign, by string, now time.Time) (Task, error) {
	t := Task{Title: q.Title, Agent: q.Agent, Plan: Plan{Pool: q.Agent == ""}}
	if q.Agent != "" {
		if _, err := Get(tx, q.Agent); err != nil {
			return t, err
		}
	}
	if err := t.plan(tx, q.TaskPlan, now); err != nil {
		return t, err
	}
	return t, t.create(tx, by, now)
}

// Alter changes a task's plan or whose it is, which takes it from whoever is doing it.
func Alter(tx *engine.Tx, q aql.AlterTask, by string, now time.Time) (Task, error) {
	t, err := getTask(tx, q.Task)
	if err != nil {
		return t, err
	}
	if t.over() {
		return t, fmt.Errorf("task %s is %s, so it cannot be changed", t.ID, t.State)
	}
	if err := t.plan(tx, q.TaskPlan, now); err != nil {
		return t, err
	}
	what := "changed"
	if q.To != nil {
		if *q.To != "" {
			if _, err := Get(tx, *q.To); err != nil {
				return t, err
			}
		}
		t.Agent, t.Pool, t.State, t.Until = *q.To, *q.To == "", Assigned, time.Time{}
		what = "handed to " + t.who()
	}
	t.At = now.UTC()
	if err := t.put(tx); err != nil {
		return t, err
	}
	return t, note(tx, t.ID, by, what, "", now)
}

// Waits says what keeps a task from being taken, or is empty. at is when that ends, if
// only time does it.
func (t *Task) Waits(tx *engine.Tx, now time.Time) (what string, at time.Time, err error) {
	if t.State != Assigned {
		return "", at, nil
	}
	for _, id := range t.After {
		d, err := getTask(tx, id)
		if err != nil {
			return "", at, err
		}
		switch {
		case d.State == Gone || d.State == Cancelled:
			return id + ", which was " + map[string]string{Gone: "given up", Cancelled: "cancelled"}[d.State], at, nil
		case d.State != Done:
			return id, at, nil
		}
	}
	if t.Start.After(now) {
		return t.Start.Format(time.RFC3339), t.Start, nil
	}
	return "", at, nil
}

// Resume takes up a task from its last checkpoint and shuts out any earlier
// holder, which may be a crashed worker that is not really dead. It may be taken before
// its time, but not before the tasks it comes after.
func Resume(tx *engine.Tx, id, agent string, now time.Time) (Task, error) {
	t, err := getTask(tx, id)
	switch {
	case err != nil:
		return t, err
	case t.State == Done:
		return t, fmt.Errorf("task %s is already done", id)
	case t.over():
		return t, fmt.Errorf("task %s is %s; RETRY TASK %s makes it available again", id, t.State, id)
	case t.Agent != agent && !(t.Pool && (t.State == Assigned || t.lapsed(now))):
		return t, fmt.Errorf("task %s is assigned to %s, not %s", id, t.who(), aql.Name(agent))
	}
	if waits, at, err := t.Waits(tx, now); err != nil {
		return t, err
	} else if waits != "" && at.IsZero() {
		return t, fmt.Errorf("task %s has to wait for %s", id, waits)
	}
	return t, t.take(tx, agent, now)
}

func (t *Task) take(tx *engine.Tx, agent string, now time.Time) error {
	t.Agent, t.State, t.Epoch, t.At = agent, Running, t.Epoch+1, now.UTC()
	t.renew(now)
	if err := t.put(tx); err != nil {
		return err
	}
	return note(tx, t.ID, agent, "taken up", "", now)
}

// Next takes the most urgent task that an agent can do now: one of its own, or one for
// anyone, which nobody is doing or whose holder let the lease run out. If there is none,
// t is nil, and soon is when the first that waits only for its time will be ready.
func Next(tx *engine.Tx, agent string, now time.Time) (t *Task, soon time.Time, err error) {
	var best string
	var lost []Task // given up by being silent too often
	for _, of := range []string{agent, ""} {
		err := kv.ScanBytes(tx, kv.Queue, of+"\x00", func(key string, _ []byte) error {
			_, order, _ := strings.Cut(key, "\x00")
			if t != nil && order > best {
				return engine.ErrStop
			}
			n, err := kv.ParseSeq(kv.Last(key))
			if err != nil {
				return fmt.Errorf("%w: %s: %v", engine.ErrCorrupt, kv.Queue, err)
			}
			x, err := getTask(tx, "t"+strconv.FormatUint(n, 10))
			if err != nil {
				return err
			}
			if x.State == Running {
				if !x.lapsed(now) {
					return nil
				}
				if x.Failures++; x.Failures >= x.tries() {
					lost = append(lost, x)
					return nil
				}
			} else if waits, at, err := x.Waits(tx, now); err != nil {
				return err
			} else if waits != "" {
				if !at.IsZero() && (soon.IsZero() || at.Before(soon)) {
					soon = at
				}
				return nil
			}
			t, best = &x, order
			return engine.ErrStop
		})
		if err != nil {
			return nil, soon, err
		}
	}
	for _, x := range lost {
		if _, err := x.end(tx, Gone, "its lease ran out too often", agent, now); err != nil {
			return nil, soon, err
		}
	}
	if t == nil {
		return nil, soon, nil
	}
	if t.State == Running {
		if err := note(tx, t.ID, t.Agent, "lease ran out", "", now); err != nil {
			return nil, soon, err
		}
	}
	return t, soon, t.take(tx, agent, now)
}

// holds checks that a session is the one working on a task.
func holds(tx *engine.Tx, id, agent string, epoch uint64) (Task, error) {
	t, err := getTask(tx, id)
	switch {
	case err != nil:
		return t, err
	case t.Agent != agent:
		return t, fmt.Errorf("task %s is assigned to %s, not %s", id, t.who(), aql.Name(agent))
	case epoch == 0:
		return t, fmt.Errorf("RESUME %s in this session first", id)
	case t.Epoch != epoch:
		return t, fmt.Errorf("task %s has been resumed by another session; stop working on it", id)
	case t.State == Done:
		return t, fmt.Errorf("task %s is already done", id)
	case t.State != Running:
		return t, fmt.Errorf("task %s is %s and no longer being done here; stop working on it", id, t.State)
	}
	return t, nil
}

// Checkpoint saves progress, and renews the lease. epoch is what taking the task gave,
// or 0 if the caller has not taken it.
func Checkpoint(tx *engine.Tx, id, agent string, epoch uint64, text string, now time.Time) error {
	t, err := holds(tx, id, agent, epoch)
	if err != nil {
		return err
	}
	t.At, t.Checkpoint = now.UTC(), text
	t.renew(now)
	if err := t.put(tx); err != nil {
		return err
	}
	return note(tx, id, agent, "checkpoint", text, now)
}

// Complete finishes a task. again is the task that follows it, if it is repeated.
func Complete(tx *engine.Tx, id, agent string, epoch uint64, result string, now time.Time) (again string, err error) {
	t, err := holds(tx, id, agent, epoch)
	if err != nil {
		return "", err
	}
	return t.end(tx, Done, result, agent, now)
}

// end puts a task in a final state, and makes the next one of those repeated.
func (t *Task) end(tx *engine.Tx, state, text, by string, now time.Time) (again string, err error) {
	t.State, t.Result, t.At, t.Until = state, text, now.UTC(), time.Time{}
	if err := t.put(tx); err != nil {
		return "", err
	}
	what := state
	if state == Done {
		what = "completed"
	}
	if err := note(tx, t.ID, by, what, text, now); err != nil || t.Every == 0 || state == Cancelled {
		return "", err
	}
	n := Task{Title: t.Title, Agent: t.Agent, Plan: Plan{Pool: t.Pool, Priority: t.Priority, Lease: t.Lease, Every: t.Every, Tries: t.Tries}}
	if t.Pool {
		n.Agent = ""
	}
	from := t.Start
	if from.IsZero() || t.Failures > 0 { // a retry has moved the start
		from = now.UTC()
	}
	late := max(0, now.Sub(from))
	n.Start = from.Add((late/t.Every + 1) * t.Every)
	if !t.Due.IsZero() && !t.Start.IsZero() {
		n.Due = n.Start.Add(t.Due.Sub(t.Start))
	}
	err = n.create(tx, by, now)
	return n.ID, err
}

// Fail records that a try did not work. The task is tried again later, each time after
// twice the pause, until it has used its retries.
func Fail(tx *engine.Tx, id, agent string, epoch uint64, why string, now time.Time) (t Task, again string, err error) {
	if t, err = holds(tx, id, agent, epoch); err != nil {
		return t, "", err
	}
	if t.Failures++; t.Failures >= t.tries() {
		again, err = t.end(tx, Gone, why, agent, now)
		return t, again, err
	}
	pause := longPause
	if t.Failures < 10 {
		pause = min(longPause, firstPause<<(t.Failures-1))
	}
	t.giveBack(now)
	t.Start = now.UTC().Add(pause)
	if err := t.put(tx); err != nil {
		return t, "", err
	}
	return t, "", note(tx, id, agent, "failed, to be tried again", why, now)
}

func (t *Task) giveBack(now time.Time) {
	t.State, t.At, t.Until = Assigned, now.UTC(), time.Time{}
	if t.Pool {
		t.Agent = ""
	}
}

// Release gives a task back without its counting as a failure.
func Release(tx *engine.Tx, id, agent string, epoch uint64, now time.Time) error {
	t, err := holds(tx, id, agent, epoch)
	if err != nil {
		return err
	}
	t.giveBack(now)
	if err := t.put(tx); err != nil {
		return err
	}
	return note(tx, id, agent, "released", "", now)
}

// Cancel ends a task that is not wanted any more, and its repetition.
func Cancel(tx *engine.Tx, id, by, why string, now time.Time) error {
	t, err := getTask(tx, id)
	if err != nil {
		return err
	}
	if t.over() {
		return fmt.Errorf("task %s is already %s", id, t.State)
	}
	_, err = t.end(tx, Cancelled, why, by, now)
	return err
}

// Retry makes a failed or cancelled task available again.
func Retry(tx *engine.Tx, id, by string, now time.Time) error {
	t, err := getTask(tx, id)
	if err != nil {
		return err
	}
	if t.State != Gone && t.State != Cancelled {
		return fmt.Errorf("task %s is %s; only one that failed or was cancelled can be retried", id, t.State)
	}
	if t.State == Gone {
		t.Every = 0 // its repetition went on without it
	}
	t.giveBack(now)
	t.Failures, t.Result, t.Start = 0, "", time.Time{}
	if err := t.put(tx); err != nil {
		return err
	}
	return note(tx, id, by, "made available again", "", now)
}

// Results lists what the tasks before a task gave.
func (t *Task) Results(tx *engine.Tx) (out []string, err error) {
	for _, id := range t.After {
		d, err := getTask(tx, id)
		if err != nil {
			return nil, err
		}
		if d.Result != "" {
			out = append(out, id+": "+d.Result)
		}
	}
	return out, nil
}

func Tasks(tx *engine.Tx) (out []Task, err error) {
	err = kv.Scan(tx, kv.Tasks, "", func(_ string, t Task) error { out = append(out, t); return nil })
	return out, err
}

// Event is something that happened to a task.
type Event struct {
	At    time.Time `json:"-"`
	Agent string
	What  string
	Text  string `json:",omitempty"`
}

const maxEventText = 200

func note(tx *engine.Tx, task, by, what, text string, now time.Time) error {
	if len(text) > maxEventText {
		n := maxEventText
		for !utf8.RuneStart(text[n]) {
			n--
		}
		text = text[:n] + "..."
	}
	for at := uint64(now.UnixNano()); ; at++ {
		key := kv.Key(task, kv.Seq(at))
		if _, ok, err := kv.Get[Event](tx, kv.Events, key); err != nil {
			return err
		} else if !ok {
			return kv.Put(tx, kv.Events, key, Event{Agent: by, What: what, Text: text})
		}
	}
}

// Events lists what happened to a task, oldest first.
func Events(tx *engine.Tx, id string) (t Task, out []Event, err error) {
	if t, err = getTask(tx, id); err != nil {
		return t, nil, err
	}
	err = kv.Scan(tx, kv.Events, id+"\x00", func(k string, e Event) error {
		n, err := kv.ParseSeq(kv.Last(k))
		e.At = time.Unix(0, int64(n)).UTC()
		out = append(out, e)
		return err
	})
	return t, out, err
}

// PruneEvents forgets what happened to tasks before a time.
func PruneEvents(tx *engine.Tx, before time.Time) (int, error) {
	var old []string
	end := kv.Seq(uint64(max(0, before.UnixNano())))
	err := kv.ScanBytes(tx, kv.Events, "", func(k string, _ []byte) error {
		if kv.Last(k) < end {
			old = append(old, k)
		}
		return nil
	})
	for _, k := range old {
		if err == nil {
			err = kv.Delete(tx, kv.Events, k)
		}
	}
	return len(old), err
}
