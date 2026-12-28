package aurex

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

// clock lets a test move time on. Set it before anything runs at once.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }
func timed(e *env) *clock {
	c := &clock{t: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
	e.db.now = c.now
	return c
}
func took(t *testing.T, s *Session) string {
	t.Helper()
	r, err := s.Exec(`NEXT TASK`)
	if err != nil {
		t.Fatal(err)
	}
	if len(r[0].Rows) == 0 {
		return ""
	}
	return fmt.Sprint(r[0].Rows[0][1])
}

func TestTaskOrder(t *testing.T) {
	e := setup(t)
	c := timed(e)
	do(t, e.s, `REGISTER AGENT bob;
		ASSIGN TASK "plain" TO user;
		ASSIGN TASK "bobs" TO bob PRIORITY 1000;
		ASSIGN TASK "urgent" TO ANYONE PRIORITY 9;
		ASSIGN TASK "due late" TO user PRIORITY 5 DUE "2027-03-01";
		ASSIGN TASK "due soon" TO ANYONE PRIORITY 5 DUE "2027-02-01";
		ASSIGN TASK "later" TO user PRIORITY 99 START AT "2027-01-02";
		ASSIGN TASK "last" TO user AFTER t1, t3 PRIORITY 50`)
	e.has(`INSPECT TASKS`, "ANYONE", "2027-01-02T00:00:00Z", "t1")
	for _, want := range []string{"urgent", "due soon", "due late", "plain"} {
		if got := took(t, e.s); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	e.has(`NEXT TASK`, "no task is ready", "the next will be at 2027-01-02")
	e.fails(`RESUME t7`, "has to wait for t1")
	e.has(`COMPLETE t1 RESULT "one"; COMPLETE t3 RESULT "three"; NEXT TASK`, "last", "t1: one; t3: three")
	c.add(24 * time.Hour)
	if got := took(t, e.s); got != "later" {
		t.Fatal(got)
	}
	e.has(`ALTER TASK t2 TO ANYONE PRIORITY 0; NEXT TASK`, "bobs")
	e.has(`HISTORY t2`, "assigned to bob", "handed to anyone", "taken up")
	e.fails(`ALTER TASK t1 PRIORITY 3`, "is done, so it cannot be changed")
}

func TestTaskFailures(t *testing.T) {
	e := setup(t)
	c := timed(e)
	do(t, e.s, `ASSIGN TASK "a" TO ANYONE RETRIES 1; ASSIGN TASK "b" TO ANYONE AFTER t1`)
	e.has(`NEXT TASK; FAIL TASK t1 BECAUSE "no net"`, "can be tried again from 2027-01-01T00:00:10Z")
	e.fails(`CHECKPOINT t1 STATE "x"`, "assigned to anyone")
	e.has(`NEXT TASK`, "no task is ready")
	c.add(11 * time.Second)
	e.has(`NEXT TASK; FAIL TASK t1 BECAUSE "still no net"`, "attempt 2", "failed for good, after 2 failures")
	e.has(`INSPECT TASKS`, "t1, which was given up", "still no net")
	e.has(`HISTORY t1`, "no net", "failed, to be tried again")
	e.fails(`RESUME t1`, "RETRY TASK t1")
	e.has(`RETRY TASK t1; NEXT TASK; RELEASE TASK t1; NEXT TASK; COMPLETE t1; NEXT TASK`, "attempt 3", "attempt 4", "took t2")
	e.has(`CANCEL TASK t2 BECAUSE "not wanted"`, "cancelled")
	e.fails(`COMPLETE t2`, "is cancelled and no longer being done")
	e.fails(`CANCEL TASK t2`, "already cancelled")

	do(t, e.s, `ASSIGN TASK "c" TO user; ASSIGN TASK "d" TO user AFTER t3; ASSIGN TASK "e" TO user AFTER t4`)
	e.fails(`ALTER TASK t3 AFTER t5`, "cannot come after itself")
	e.fails(`ALTER TASK t3 AFTER t3`, "cannot come after itself")
	e.fails(`ASSIGN TASK "f" TO user AFTER t99`, "does not exist")
	e.fails(`ALTER TASK t3`, "expected TO, PRIORITY")
	e.fails(`ASSIGN TASK "f" TO user PRIORITY 1001`, "at most 1000")
	e.has(`ALTER TASK t4 AFTER NONE; RESUME t4`, "resumed t4")
}

func TestTaskLeases(t *testing.T) {
	e := setup(t)
	c := timed(e)
	do(t, e.s, `REGISTER AGENT bob; ASSIGN TASK "poison" TO ANYONE LEASE 1 MINUTE RETRIES 1`)
	bob := e.session("bob", true)
	e.has(`NEXT TASK`, "at least every 1m0s")
	c.add(50 * time.Second)
	e.has(`CHECKPOINT t1 STATE "half"`)
	c.add(50 * time.Second) // renewed by the checkpoint
	if got := took(t, bob); got != "" {
		t.Fatal("took a task that is being done")
	}
	fails(t, bob, `RESUME t1`, "assigned to user")
	c.add(20 * time.Second)
	contains(t, "", do(t, bob, `NEXT TASK`), []string{"attempt 2", "half"})
	e.fails(`CHECKPOINT t1 STATE "x"`, "assigned to bob")
	c.add(2 * time.Minute)
	e.has(`NEXT TASK`, "no task is ready") // it has stopped two workers
	e.has(`INSPECT TASKS`, "failed", "its lease ran out too often")
	e.has(`HISTORY t1`, "lease ran out")
}

func TestRepeatedTasks(t *testing.T) {
	e := setup(t)
	c := timed(e)
	do(t, e.s, `ASSIGN TASK "report" TO ANYONE EVERY 1 DAY START AT "2027-01-01" DUE "2027-01-01T06:00:00Z"`)
	c.add(50 * time.Hour) // two are missed and not made up for
	e.has(`NEXT TASK; COMPLETE t1`, "t2 will repeat it")
	e.has(`INSPECT TASKS`, "2027-01-04T06:00:00Z", "2027-01-04T00:00:00Z")
	e.has(`CANCEL TASK t2; INSPECT TASKS`, "cancelled")
	if strings.Contains(do(t, e.s, `INSPECT TASKS`), "t3") {
		t.Fatal("a cancelled task was repeated")
	}
}

func TestTaskRights(t *testing.T) {
	e := setup(t)
	do(t, e.s, `REGISTER AGENT bob; REGISTER AGENT eve SANDBOXED; REVOKE ALL FROM bob;
		ASSIGN TASK "x" TO ANYONE; ASSIGN TASK "y" TO user PRIORITY 3`)
	bob, eve := e.session("bob", true), e.session("eve", true)
	contains(t, "", do(t, bob, `NEXT TASK; CHECKPOINT t1 STATE "s"; HISTORY t1; RELEASE TASK t1`), []string{"took t1", "checkpoint"})
	fails(t, bob, `HISTORY t2`, "no permission to see")
	fails(t, bob, `CANCEL TASK t1`, "may only")
	fails(t, eve, `CANCEL TASK t1`, "sandboxed")
	fails(t, eve, `ASSIGN TASK "z" TO ANYONE`, "sandboxed")
	contains(t, "", do(t, eve, `NEXT TASK; COMPLETE t1`), []string{"completed"})
}

// Many workers empty a queue at once. Each task must be done exactly once, and only
// after those before it.
func TestTasksAtOnce(t *testing.T) {
	e := setup(t)
	e.db.now = time.Now
	const tasks = 60
	for i := range tasks {
		after := ""
		if i >= 10 {
			after = fmt.Sprintf(" AFTER t%d", i-9)
		}
		do(t, e.s, fmt.Sprintf(`ASSIGN TASK "%d" TO ANYONE PRIORITY %d%s`, i, i%7, after))
	}
	var mu sync.Mutex
	done := map[string]int{}
	var wg sync.WaitGroup
	for range 8 {
		s := e.session("user", false)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				r, err := s.Exec(`NEXT TASK`)
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				n := len(done)
				mu.Unlock()
				if len(r[0].Rows) == 0 {
					if n == tasks {
						return
					}
					time.Sleep(time.Millisecond)
					continue
				}
				id, title := r[0].Rows[0][0].(string), r[0].Rows[0][1].(string)
				var i int
				fmt.Sscan(title, &i)
				mu.Lock()
				if i >= 10 && done[fmt.Sprint(i-10)] == 0 {
					t.Errorf("task %d came before %d", i, i-10)
				}
				done[title]++
				if done[title] > 1 {
					t.Errorf("task %s was done twice", title)
				}
				mu.Unlock()
				if _, err := s.Exec(`COMPLETE ` + id); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// Databases whose tasks have no plan stay readable by earlier versions, and tasks made
// before the queue get into it.
func TestQueueBegins(t *testing.T) {
	fs := vfs.NewMem()
	open := func() (*DB, *Session) {
		db, err := Open("/db", Options{Engine: engine.Options{FS: fs}})
		if err != nil {
			t.Fatal(err)
		}
		s, _ := db.Session("user", false)
		return db, s
	}
	db, s := open()
	do(t, s, `ASSIGN TASK "old" TO user; RESUME t1; CHECKPOINT t1 STATE "1"; ASSIGN TASK "older" TO user; RESUME t2; COMPLETE t2; ASSIGN TASK "new" TO user`)
	if f, _ := db.eng.Format(); f == 4 {
		t.Fatal("plain tasks need format 4")
	}
	db.Close()
	db, s = open()
	defer db.Close()
	if got := took(t, s); got != "new" {
		t.Fatal(got)
	}
	if f, _ := db.eng.Format(); f != 4 {
		t.Fatal("format is", f)
	}
	contains(t, "", do(t, s, `BEGIN CONCURRENT; ASSIGN TASK "c" TO ANYONE PRIORITY 3; NEXT TASK; COMMIT`), []string{"took t4", "committed"})
	do(t, s, `BEGIN; ASSIGN TASK "d" TO ANYONE; NEXT TASK; ROLLBACK`)
	fails(t, s, `COMPLETE t5`, "does not exist")
}
