package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/server/local"
)

const retryPeriod = 2 * time.Second

// follow keeps a copy of a database in another folder until it is stopped, and serves it to
// those who want to read it. If the connection is lost it goes on trying, but not after an
// error that would only happen again.
func (o options) follow(opts aurex.Options) error {
	from := o.dir
	if local.IsAddress(from) {
		from = "the server" // the address holds the token
	} else {
		k, err := o.connect(agent.Default, false) // starts a server if there is none
		if err != nil {
			return err
		}
		defer k.Close()
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	f, err := local.DialFollow(o.dir) // first, so as not to make a folder for nothing
	if err != nil {
		return err
	}
	c, err := aurex.OpenCopy(o.target, opts)
	if err != nil {
		return errors.Join(err, f.Close())
	}
	w := &follower{o: o, from: from, c: c, f: f, stopServer: make(chan os.Signal, 1), served: make(chan error, 1)}
	if c.DB() != nil { // it can be read before it has caught up
		w.serve()
	}
	ended := make(chan error, 1)
	go func() { ended <- w.run() }()
	served := w.served
wait:
	select {
	case err = <-ended:
	case err = <-served:
		w.served <- nil // for the end of this
		if o.listen == "" && o.web == "" {
			// Some disks cannot hold a socket. Copying matters more.
			say("the copy cannot be read while it follows: %v", err)
			served = nil
			goto wait
		}
		w.end()
		err = errors.Join(err, <-ended)
	case <-stop:
		w.end()
		err = <-ended
		say("stopped%s", asOf(w.last))
	}
	if w.serving {
		w.stopServer <- os.Interrupt
		err = errors.Join(err, <-w.served)
	}
	return errors.Join(err, c.Close())
}

func say(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }

type follower struct {
	o    options
	from string
	c    *aurex.Copy
	last engine.Batch

	mu    sync.Mutex
	f     *local.Follower // the present connection
	ended bool

	serving    bool // set before run, or by it
	stopServer chan os.Signal
	served     chan error
}

// serve lets others read the copy.
func (w *follower) serve() {
	w.serving = true
	go func() {
		w.served <- serveUntil(w.stopServer, w.c.DB(), w.o.target, w.o.listen, w.o.web, 0, false, 0)
	}()
}

// end makes run return nil.
func (w *follower) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ended = true
	w.f.Close()
}

func (w *follower) run() error {
	for {
		first := true
		err := w.f.Into(w.c, func(b engine.Batch) {
			if !w.serving {
				w.serve()
			}
			if first {
				say("%s is up to date with %s and follows it (%d pages received) - press Ctrl-C to stop", w.o.target, w.from, b.Pages)
			}
			first, w.last = false, b
		})
		w.f.Close()
		if !errors.Is(err, engine.ErrFeedLost) {
			return err
		}
		if w.isEnded() {
			return nil
		}
		say("%v\ntrying to connect again; the copy is kept%s", err, asOf(w.last))
		for {
			time.Sleep(retryPeriod)
			f, err := local.DialFollow(w.o.dir)
			if err == nil {
				w.mu.Lock()
				w.f = f
				if w.ended {
					f.Close()
				}
				w.mu.Unlock()
				break
			}
			if errors.As(err, new(local.Refused)) {
				return err
			}
			if w.isEnded() {
				return nil
			}
		}
	}
}

func (w *follower) isEnded() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.ended }

func asOf(b engine.Batch) string {
	if b.At.IsZero() {
		return ""
	}
	return ", and has everything up to " + b.At.Format(time.DateTime) + " or later"
}

// samePlace reports whether two paths lead to one folder.
func samePlace(a, b string) bool {
	x, xerr := os.Stat(a)
	y, yerr := os.Stat(b)
	if xerr == nil && yerr == nil {
		return os.SameFile(x, y)
	}
	a, aerr := filepath.Abs(a)
	b, berr := filepath.Abs(b)
	return aerr == nil && berr == nil && a == b
}
