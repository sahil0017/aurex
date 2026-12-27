// Command aurex-cli is the AQL shell, and the MCP server for AI agents.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/server/local"
	"github.com/sahil0017/aurex/server/mcp"
)

const usage = `usage: aurex-cli -db DIR [-cache MB] [-agent NAME] [-c AQL | mcp | serve]

  aurex-cli -db DIR                    interactive AQL shell, or run AQL from a pipe
  aurex-cli -db DIR -c "RECALL *"      run AQL and exit
  aurex-cli -db DIR -agent NAME mcp    serve an AI agent over MCP on stdin/stdout
  aurex-cli -db DIR serve              share the database until stopped with Ctrl-C

Only one process can open a database. While "serve" is running, the other forms
connect to it instead, so any number can be used at once.

With "serve", -attached stops the server when its standard input closes, so that a
program which starts one does not leave it running.

-cache is the memory for recently used data, in MB. The default is 32. It has no
effect when connecting to a server.

The database is created if it does not exist. With -agent, the session is locked
to that registered agent. Type HELP; in the shell for the language.
`

func main() {
	dir := flag.String("db", "", "database directory")
	name := flag.String("agent", "", "registered agent to act as")
	code := flag.String("c", "", "AQL to run")
	cache := flag.Int("cache", 32, "cache size in MB")
	attached := flag.Bool("attached", false, "with serve, stop when standard input closes")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()
	mode := flag.Arg(0)
	if *dir == "" || *cache < 1 || flag.NArg() > 1 || mode != "" && *code != "" ||
		mode != "" && mode != "mcp" && mode != "serve" ||
		mode == "mcp" && *name == "" || mode == "serve" && *name != "" ||
		mode != "serve" && *attached {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*dir, *name, *code, mode, *cache, *attached); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// session is an aurex.Session here or on a server.
type session interface {
	mcp.Session
	InTransaction() bool
	Close()
}

const pagesPerMB = 1 << 20 / 8192

func run(dir, name, code, mode string, cache int, attached bool) error {
	locked := name != ""
	if !locked {
		name = agent.Default
	}
	if mode != "serve" {
		k, err := local.Dial(dir, name, locked)
		if err == nil {
			defer k.Close()
			return use(k, code, mode)
		}
		if !errors.Is(err, local.ErrNoServer) {
			return err
		}
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, "creating a new database in", dir)
	}
	db, err := aurex.Open(dir, aurex.Options{Engine: engine.Options{CachePages: cache * pagesPerMB}})
	if errors.Is(err, syscall.EWOULDBLOCK) {
		if k, err := local.Dial(dir, name, locked); err == nil { // only when asked to serve
			k.Close()
			return errors.New("a server is already running for this database")
		}
		return fmt.Errorf("%w\nto share it, stop that process and run: aurex-cli -db DIR serve", err)
	}
	if err != nil {
		return err
	}
	if mode == "serve" {
		return errors.Join(serve(db, dir, attached), db.Close())
	}
	s, err := db.Session(name, locked)
	if err == nil {
		err = use(s, code, mode)
		s.Close()
	}
	return errors.Join(err, db.Close())
}

func serve(db *aurex.DB, dir string, attached bool) error {
	srv, err := local.Listen(db, dir)
	if err != nil {
		return err
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	if attached {
		// Whatever started this holds the other end, which closes however it ends.
		go func() {
			io.Copy(io.Discard, os.Stdin)
			stop <- os.Interrupt
		}()
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve() }()
	fmt.Fprintln(os.Stderr, "serving", dir, "- press Ctrl-C to stop")
	select {
	case <-stop:
		fmt.Fprintln(os.Stderr, "stopping")
	case err = <-served:
	}
	return errors.Join(err, srv.Close())
}

func use(s session, code, mode string) error {
	if mode == "mcp" {
		return mcp.Serve(s, os.Stdin, os.Stdout)
	}
	if code != "" {
		return exec(s, code)
	}
	if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		return shell(s)
	}
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	return exec(s, string(b))
}

func exec(s session, text string) error {
	results, err := s.Exec(text)
	for _, r := range results {
		show(os.Stdout, r)
	}
	return err
}

func shell(s session) error {
	fmt.Println("AUREX shell. End statements with ; and type HELP; for the language or exit to leave.")
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 64<<20)
	text := ""
	for {
		if text == "" {
			mark := ">"
			if s.InTransaction() {
				mark = "*>"
			}
			fmt.Printf("%s@%s%s ", s.Agent(), s.Branch(), mark)
		} else {
			fmt.Print("   ... ")
		}
		if !in.Scan() {
			fmt.Println()
			return in.Err()
		}
		line := strings.TrimSpace(in.Text())
		if text == "" {
			switch strings.ToLower(strings.TrimSuffix(line, ";")) {
			case "":
				continue
			case "exit", "quit":
				return nil
			}
		}
		text += line + "\n"
		if !strings.HasSuffix(line, ";") {
			continue
		}
		if err := exec(s, text); err != nil {
			fmt.Println("error:", err)
		}
		text = ""
	}
}

// printable keeps stored text from moving the cursor or breaking the table.
func printable(v any) string {
	if v == nil {
		return ""
	}
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if r < 32 || r >= 127 && r < 160 {
			return '?'
		}
		return r
	}, fmt.Sprint(v))
}

func show(out io.Writer, r *aurex.Result) {
	if len(r.Rows) > 0 {
		// Leave out columns that are empty in every row.
		var keep []int
		for i := range r.Columns {
			for _, row := range r.Rows {
				if printable(row[i]) != "" {
					keep = append(keep, i)
					break
				}
			}
		}
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		line := func(cell func(i int) string) {
			var cells []string
			for _, i := range keep {
				cells = append(cells, cell(i))
			}
			fmt.Fprintln(w, strings.Join(cells, "\t"))
		}
		line(func(i int) string { return strings.ToUpper(r.Columns[i]) })
		for _, row := range r.Rows {
			line(func(i int) string { return printable(row[i]) })
		}
		w.Flush()
	}
	if r.Message != "" {
		fmt.Fprintln(out, r.Message)
	}
	for _, n := range r.Notices {
		fmt.Fprintln(out, "note:", n)
	}
}
