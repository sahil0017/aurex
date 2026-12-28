package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/server/local"
)

// makeCluster makes the folder part of a cluster, new or not.
func (o options) makeCluster(opts aurex.Options) error {
	if o.mode == "join" {
		me, err := local.JoinCluster(o.dir, opts, o.target)
		if err != nil {
			return err
		}
		fmt.Printf("%s is ready to be %s; now run: aurex-cli -db %[1]s serve\n", o.dir, me)
		return nil
	}
	if _, err := os.Stat(o.dir); err != nil {
		return err // rather than make a new database, perhaps in the wrong place
	}
	if local.IsNode(o.dir) {
		return fmt.Errorf("%s is part of a cluster already", o.dir)
	}
	join, err := local.StartCluster(o.dir, opts, strings.Split(o.target, ","))
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return inUse{fmt.Errorf("%w\nstop whatever is using the database first", err)}
	}
	if err != nil {
		return err
	}
	fmt.Println("Run each of these on its own server. The addresses hold a secret: whoever has one can join.")
	for _, j := range join {
		fmt.Printf("  aurex-cli -db FOLDER join '%s'\n", j)
	}
	fmt.Printf("Then on every server: aurex-cli -db FOLDER serve\nand here:             aurex-cli -db %s serve\n", o.dir)
	return nil
}

// serveNode runs a server of a cluster until it is stopped.
func (o options) serveNode(opts aurex.Options) error {
	if o.web != "" || o.copies != 0 || o.idle != 0 {
		return errors.New("a server of a cluster has no -web, -copies or -idle; it always waits for more than half of the servers")
	}
	n, err := local.NewNode(o.dir, opts)
	if err != nil {
		return err
	}
	n.Log = func(text string) { say("%s %s", time.Now().Format(time.DateTime), text) }
	listen := o.listen
	if listen == "" {
		_, port, err := net.SplitHostPort(n.Me())
		if err != nil {
			return err
		}
		listen = ":" + port
	}
	defer n.Stop()
	if err := n.ListenNetwork(listen); err != nil {
		return err
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	if o.attached {
		go func() {
			io.Copy(io.Discard, os.Stdin)
			stop <- os.Interrupt
		}()
	}
	go func() {
		<-stop
		say("stopping")
		n.Stop()
	}()
	say("serving %s as %s of a cluster - press Ctrl-C to stop", o.dir, n.Me())
	err = n.Run()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return inUse{err}
	}
	return err
}
