package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/server/local"
)

const (
	exitInUse   = 3                // how a server says that another process has the database
	defaultIdle = time.Minute      // for a server started in the background
	noStart     = -1               // for idle: use only a server that runs already
	inUsePeriod = 30 * time.Second // to wait for that process to share it, or to finish, before giving up
)

// inUse is the error when another process has the database open.
type inUse struct{ error }

func (e inUse) Unwrap() error { return e.error }

// errStopped means that a server started, and stopped as nobody had connected to it yet.
var errStopped = errors.New("the server stopped before it was used")

// connect starts a session on the server for the database, starting one in the background if
// there is none. Any number of processes may do this at once: the lock on the database lets
// one server have it, and the others find that one.
func (o options) connect(agent string, locked bool) (*local.Client, error) {
	var begun time.Time // when this first had to try again
	for {
		k, err := local.DialTenant(o.dir, o.tenant, agent, locked)
		if !errors.Is(err, local.ErrNoServer) {
			return k, err
		}
		if o.idle == noStart {
			return nil, engine.ErrCluster
		}
		k, err = o.start(agent, locked)
		if !errors.As(err, new(inUse)) && !errors.Is(err, errStopped) {
			return k, err
		}
		if begun.IsZero() {
			begun = time.Now()
		} else if time.Since(begun) > inUsePeriod {
			return nil, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// start starts a server and connects to it, or to another that was quicker.
func (o options) start(agent string, locked bool) (*local.Client, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// Not a pipe, as the server will outlive whoever would read it.
	out, err := os.CreateTemp("", "aurex")
	if err != nil {
		return nil, err
	}
	defer out.Close()
	defer os.Remove(out.Name())
	idle := o.idle
	if idle == 0 {
		idle = defaultIdle
	}
	cmd := osexec.Command(self, "-db", o.dir, "-key-file", o.keyFile, "-cache", strconv.Itoa(o.cache), "-idle", idle.String(), "serve")
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // so that Ctrl-C here does not stop it
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for {
		k, err := local.DialTenant(o.dir, o.tenant, agent, locked)
		if !errors.Is(err, local.ErrNoServer) {
			return k, err
		}
		select {
		case <-time.After(5 * time.Millisecond): // it may take long to recover a large database
		case <-ended:
			if cmd.ProcessState.Success() {
				return nil, errStopped
			}
			b, err := io.ReadAll(io.NewSectionReader(out, 0, 64<<10))
			if err != nil {
				return nil, err
			}
			text := strings.TrimSpace(string(b))
			if _, after, ok := strings.Cut("\n"+text, "\nerror: "); ok {
				text = after
			}
			err = fmt.Errorf("could not start a server: %s", text)
			if cmd.ProcessState.ExitCode() == exitInUse {
				err = inUse{err}
			}
			return nil, err
		}
	}
}
