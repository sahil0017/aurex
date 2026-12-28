package aql

import (
	"fmt"
	"slices"
	"time"
)

const planWords = "PRIORITY, AFTER, START AT, DUE, LEASE, RETRIES or EVERY"

const (
	MaxPriority = 1000
	maxRetries  = 1000
	maxAfter    = 1000
)

// taskPlan reads the clauses that say when a task is to be done.
func (p *parser) taskPlan() (s TaskPlan) {
	once := func(set bool, clause string) {
		if set {
			p.i--
			p.fail(clause + " is given twice")
		}
	}
	upTo := func(most int) *int {
		at := p.i
		n := p.nonNegCount()
		if n > most {
			p.i = at
			p.fail(fmt.Sprintf("expected at most %d", most))
		}
		return &n
	}
	for {
		switch {
		case p.word("PRIORITY"):
			once(s.Priority != nil, "PRIORITY")
			s.Priority = upTo(MaxPriority)
		case p.word("AFTER"):
			once(s.After != nil, "AFTER")
			s.After = []string{}
			for !p.word("NONE") {
				if t := p.task(); !slices.Contains(s.After, t) {
					s.After = append(s.After, t)
				}
				if len(s.After) > maxAfter {
					p.fail(fmt.Sprintf("a task can come after at most %d others", maxAfter))
				}
				if !p.punct(",") {
					break
				}
			}
		case p.word("START", "AT"):
			once(s.Start != nil, "START AT")
			s.Start = p.timeOrNone()
		case p.word("DUE"):
			once(s.Due != nil, "DUE")
			s.Due = p.timeOrNone()
		case p.word("LEASE"):
			once(s.Lease != nil, "LEASE")
			s.Lease = p.duration()
		case p.word("EVERY"):
			once(s.Every != nil, "EVERY")
			s.Every = p.duration()
		case p.word("RETRIES"):
			once(s.Retries != nil, "RETRIES")
			s.Retries = upTo(maxRetries)
		default:
			return s
		}
	}
}

// timeOrNone reads a time, or NONE as the zero time.
func (p *parser) timeOrNone() *time.Time {
	if p.word("NONE") {
		return &time.Time{}
	}
	return p.time()
}

// duration reads a time span such as 5 MINUTES, or NONE as zero.
func (p *parser) duration() *time.Duration {
	var d time.Duration
	if p.word("NONE") {
		return &d
	}
	at := p.i
	n := time.Duration(p.count())
	switch {
	case p.word("SECONDS"), p.word("SECOND"):
		d = time.Second
	case p.word("MINUTES"), p.word("MINUTE"):
		d = time.Minute
	case p.word("HOURS"), p.word("HOUR"):
		d = time.Hour
	case p.word("DAYS"), p.word("DAY"):
		d = 24 * time.Hour
	default:
		p.fail("expected SECONDS, MINUTES, HOURS or DAYS")
	}
	if n > 10*365*24*time.Hour/d {
		p.i = at
		p.fail("expected at most ten years")
	}
	d *= n
	return &d
}
