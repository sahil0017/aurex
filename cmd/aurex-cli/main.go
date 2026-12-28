// Command aurex-cli is the AQL shell, and the MCP server for AI agents.
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/agent"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/query/aql"
	"github.com/sahil0017/aurex/server/local"
	"github.com/sahil0017/aurex/server/mcp"
	"github.com/sahil0017/aurex/server/web"
)

const usage = `usage: aurex-cli -db DIR [options] [-c AQL | mcp | pipe | start | serve | backup FOLDER | follow FOLDER | promote | compact
                               | cluster HOSTS | join ADDRESS]

  aurex-cli -db DIR                    interactive AQL shell, or run AQL from a pipe
  aurex-cli -db DIR -c "RECALL *"      run AQL and exit
  aurex-cli -db DIR -agent NAME mcp    serve an AI agent over MCP on stdin/stdout
  aurex-cli -db DIR pipe               serve a program in any language on stdin/stdout
  aurex-cli -db DIR start              share the database in the background while it is used
  aurex-cli -db DIR serve              share the database until stopped with Ctrl-C
  aurex-cli -db DIR backup FOLDER      copy the database, even while it is used
  aurex-cli -db DIR follow FOLDER      keep a copy up to date in another folder, until stopped
  aurex-cli -db FOLDER promote         turn such a copy into a database of its own
  aurex-cli -db DIR compact            make the file as small as it can be, while not in use
  aurex-cli -db DIR cluster HOSTS      make the database the first of a cluster of servers
  aurex-cli -db FOLDER join ADDRESS    make an empty folder another server of the cluster
  aurex-cli keygen FILE                make a key for an encrypted database

Only one process can open a database. While "serve" is running, the other forms
connect to it instead, so any number can be used at once.

"pipe" reads a request on each line, such as {"AQL":"RECALL $1","Args":{"1":"acme"}}, and
writes a line of JSON in reply to each. It uses the server that is running, or else does what
"start" does. That server stops when nothing has used it for a minute, or for the time given
with -idle, such as -idle 10m. "serve" has no such limit unless it is given.

With "serve", -listen ADDRESS also serves other computers and containers, for example
-listen :7878. They log in with a token, made with CREATE TOKEN FOR agent, and connect
by giving -db the address that comes with it, or by setting AUREX_URL to it.

With "serve", -copies N makes every change wait until N copies made with "follow" have saved
it too, and refuses changes while fewer are connected.

"follow" can copy from another computer too: give -db an address made with CREATE TOKEN TO
COPY. After an interruption it receives only what differs. Meanwhile the copy can be read with
-db FOLDER, and -listen and -web work as with "serve". It can be changed only after "promote",
for which "follow" must be stopped, and then no longer follows.

"cluster" is for three or more servers that each have a copy, and go on without one that is
lost. HOSTS are their addresses, this one first: a:7878,b:7878,c:7878. It prints what to run on
each of the others. Then run "serve" on all of them, which listens on that port, or on -listen.
One server leads, and saves a change once more than half have it. If it is lost the others
choose another. Clients give all the addresses, as CREATE TOKEN does, and find the leader.

With "serve", -web ADDRESS serves a page for using the database in a browser on this
computer, for example -web localhost:7879. It asks for a token too.

-key-file FILE, or AUREX_KEY_FILE, is the key of an encrypted database. A new database
given a key is encrypted. If the key is lost, so is the data. To encrypt an existing
database, or change its key, close it and use: -new-key-file FILE backup FOLDER

With "serve", -attached stops the server when its standard input closes, so that a
program which starts one does not leave it running.

-cache is the memory for recently used data, in MB. The default is 32. It has no
effect when connecting to a server.

The database is created if it does not exist. With -agent, the session is locked
to that registered agent. With -tenant NAME, it stays in that tenant. Type HELP; in the shell for the language.
`

func main() {
	dir := flag.String("db", "", "database directory")
	name := flag.String("agent", "", "registered agent to act as")
	tenant := flag.String("tenant", "", "tenant to work in")
	code := flag.String("c", "", "AQL to run")
	cache := flag.Int("cache", 32, "cache size in MB")
	listen := flag.String("listen", "", "with serve, a network address to serve too")
	page := flag.String("web", "", "with serve, an address for the web page")
	keyFile := flag.String("key-file", os.Getenv("AUREX_KEY_FILE"), "file holding the encryption key")
	newKeyFile := flag.String("new-key-file", "", "with backup, file holding the key for the copy")
	attached := flag.Bool("attached", false, "with serve, stop when standard input closes")
	idle := flag.Duration("idle", 0, "with serve, start or pipe, stop the server when unused for this long")
	copies := flag.Int("copies", 0, "with serve, how many copies must save each change")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()
	mode, target := flag.Arg(0), flag.Arg(1)
	if mode == "keygen" && flag.NArg() == 2 {
		if err := keygen(target); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	if *dir == "" {
		*dir = os.Getenv("AUREX_URL")
	}
	remote := local.IsAddress(*dir)
	if *dir == "" || *cache < 1 || flag.NArg() > 2 || (target != "") != (mode == "backup" || mode == "follow" || mode == "cluster" || mode == "join") || mode != "" && *code != "" ||
		mode != "" && mode != "mcp" && mode != "pipe" && mode != "start" && mode != "serve" && mode != "backup" && mode != "compact" && mode != "follow" && mode != "promote" && mode != "cluster" && mode != "join" ||
		mode == "mcp" && *name == "" && !remote || remote && (mode == "serve" || mode == "start" || mode == "backup" || mode == "compact" || mode == "promote" || mode == "cluster" || mode == "join" || *name != "") ||
		mode != "serve" && mode != "follow" && (*listen != "" || *page != "") || mode != "backup" && *newKeyFile != "" || (mode == "serve" || mode == "start" || mode == "compact" || mode == "follow" || mode == "promote" || mode == "cluster" || mode == "join") && *name != "" ||
		mode != "serve" && (*attached || *copies != 0) || *copies < 0 || *tenant != "" && (remote || mode != "" && mode != "mcp" && mode != "pipe") ||
		*idle < 0 || *idle > 0 && (remote || *listen != "" || *page != "" || mode != "serve" && mode != "start" && mode != "pipe") {
		flag.Usage()
		os.Exit(2)
	}
	o := options{*dir, *tenant, *name, *code, mode, target, *listen, *page, *keyFile, *newKeyFile, *cache, *copies, *attached, *idle}
	if err := o.run(); err != nil {
		if mode == "pipe" { // where the program is looking
			json.NewEncoder(os.Stdout).Encode(map[string]any{"Results": nil, "Error": err.Error()})
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		if errors.As(err, new(inUse)) {
			os.Exit(exitInUse)
		}
		os.Exit(1)
	}
}

// session is an aurex.Session here or on a server.
type session interface {
	mcp.Session
	InTransaction() bool
	Tenant() string
	Close()
}

// confirmTime is how long copies have to confirm a change.
const confirmTime = 10 * time.Second

const pagesPerMB = 1 << 20 / 8192

type options struct {
	dir, tenant, name, code, mode, target string
	listen, web, keyFile, newKeyFile      string
	cache, copies                         int
	attached                              bool
	idle                                  time.Duration
}

func keygen(path string) error {
	b := make([]byte, vfs.KeySize)
	rand.Read(b)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, hex.EncodeToString(b))
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		fmt.Fprintln(os.Stderr, "wrote", path, "- keep a copy somewhere safe; without it the data cannot be read")
	}
	return err
}

func readKey(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(key) != vfs.KeySize {
		return nil, fmt.Errorf("%s does not hold a key; make one with: aurex-cli keygen FILE", path)
	}
	return key, nil
}

func (o options) run() error {
	dir, name, code, mode := o.dir, o.name, o.code, o.mode
	if mode == "follow" {
		key, err := readKey(o.keyFile)
		if err != nil {
			return err
		}
		if !local.IsAddress(dir) {
			if _, err := os.Stat(dir); err != nil {
				return err // rather than follow a new, empty database
			}
			if samePlace(dir, o.target) {
				return errors.New("a database cannot follow itself; give another folder")
			}
		}
		return o.follow(aurex.Options{Engine: engine.Options{CachePages: o.cache * pagesPerMB, Key: key}})
	}
	if local.IsAddress(dir) {
		k, err := local.DialNetwork(dir)
		if err != nil {
			return err
		}
		defer k.Close()
		if mode == "pipe" {
			return k.Pipe(os.Stdin, os.Stdout)
		}
		return use(k, code, mode)
	}
	if mode == "backup" {
		to, err := filepath.Abs(o.target) // a server may be running elsewhere
		if err != nil {
			return err
		}
		if _, err := os.Stat(dir); err != nil {
			return err
		}
		code = `BACKUP TO "` + strings.ReplaceAll(to, `"`, `""`) + `"`
	}
	key, err := readKey(o.keyFile)
	if err != nil {
		return err
	}
	opts := aurex.Options{Engine: engine.Options{CachePages: o.cache * pagesPerMB, Key: key}}
	if mode == "compact" {
		return compact(dir, opts)
	}
	if mode == "cluster" || mode == "join" {
		return o.makeCluster(opts)
	}
	if local.IsNode(dir) {
		if mode == "serve" {
			return o.serveNode(opts)
		}
		if mode == "start" || mode == "pipe" { // these would start a server that stops when unused
			o.idle = noStart
		}
	}
	if mode == "promote" {
		if err := aurex.Promote(dir, opts); err != nil {
			return err
		}
		fmt.Println(dir, "is now a database of its own; make sure that nothing writes to the one it followed")
		return nil
	}
	locked := name != ""
	if !locked {
		name = agent.Default
	}
	if mode == "start" || mode == "pipe" {
		k, err := o.connect(name, locked)
		if err != nil {
			return err
		}
		defer k.Close()
		if mode == "start" {
			return nil
		}
		return k.Pipe(os.Stdin, os.Stdout)
	}
	if mode != "serve" && o.newKeyFile == "" {
		k, err := local.DialTenant(dir, o.tenant, name, locked)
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
	db, err := aurex.Open(dir, opts)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		if k, err := local.Dial(dir, name, locked); err == nil { // only when asked to serve
			k.Close()
			if o.newKeyFile != "" {
				return errors.New("stop the server first, to make a copy with another key")
			}
			return inUse{errors.New("a server is already running for this database")}
		}
		return inUse{fmt.Errorf("%w\nto share it, stop that process and run: aurex-cli -db DIR serve", err)}
	}
	if err != nil {
		return err
	}
	local.UseShards(db)
	if mode == "serve" {
		return errors.Join(serve(db, dir, o.listen, o.web, o.copies, o.attached, o.idle), db.Close())
	}
	if o.newKeyFile != "" {
		key, err := readKey(o.newKeyFile)
		if err == nil {
			err = db.CopyTo(o.target, key)
		}
		if err == nil {
			fmt.Println("copied to", o.target, "with the new key")
		}
		return errors.Join(err, db.Close())
	}
	in := db
	if o.tenant != "" {
		in, err = db.Tenant(o.tenant)
		if e := (*aurex.Elsewhere)(nil); errors.As(err, &e) {
			k, err := local.DialShard(e, name, locked)
			if err == nil {
				err = use(k, code, mode)
				k.Close()
			}
			return errors.Join(err, db.Close())
		}
		if err != nil {
			return errors.Join(err, db.Close())
		}
	}
	s, err := in.Session(name, locked)
	if err == nil {
		err = use(s, code, mode)
		s.Close()
	}
	return errors.Join(err, db.Close())
}

func compact(dir string, opts aurex.Options) error {
	if _, err := os.Stat(filepath.Join(dir, "data.aurex")); err != nil {
		return err // rather than make a new database
	}
	before, after, err := aurex.Compact(dir, opts)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return fmt.Errorf("%w\nstop whatever is using the database first", err)
	}
	if err == nil {
		fmt.Printf("%.1f MB became %.1f MB\n", float64(before)/(1<<20), float64(after)/(1<<20))
	}
	return err
}

func serve(db *aurex.DB, dir, listen, page string, copies int, attached bool, idle time.Duration) error {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	return serveUntil(stop, db, dir, listen, page, copies, attached, idle)
}

func serveUntil(stop chan os.Signal, db *aurex.DB, dir, listen, page string, copies int, attached bool, idle time.Duration) error {
	srv, err := local.Listen(db, dir)
	if err != nil {
		return err
	}
	if listen != "" {
		at, fingerprint, err := srv.ListenNetwork(listen)
		if err != nil {
			return errors.Join(err, srv.Close())
		}
		fmt.Fprintf(os.Stderr, "listening on %s; clients log in with aurex://AGENT:TOKEN@HOST:%d?cert=%s\n", at, at.(*net.TCPAddr).Port, fingerprint)
	}
	served := make(chan error, 2)
	closeWeb := func() error { return nil }
	if page != "" {
		ui, err := web.Listen(db, page)
		if err != nil {
			return errors.Join(err, srv.Close())
		}
		closeWeb = ui.Close
		go func() { served <- ui.Serve() }()
		fmt.Fprintf(os.Stderr, "web page on http://localhost:%d; log in with a token from: CREATE TOKEN FOR user\n", ui.Addr().(*net.TCPAddr).Port)
	}
	db.Warm()
	if copies > 0 { // after the server has written what it needs itself
		db.RequireCopies(copies, confirmTime)
		fmt.Fprintf(os.Stderr, "each change waits for %d of the copies that follow; without them, changes are refused\n", copies)
	}
	if attached {
		// Whatever started this holds the other end, which closes however it ends.
		go func() {
			io.Copy(io.Discard, os.Stdin)
			stop <- os.Interrupt
		}()
	}
	if idle > 0 {
		srv.CloseUnused(idle)
	}
	go func() { served <- srv.Serve() }()
	fmt.Fprintln(os.Stderr, "serving", dir, "- press Ctrl-C to stop")
	select {
	case <-stop:
		fmt.Fprintln(os.Stderr, "stopping")
	case err = <-served:
	}
	// First the page, as clients of the other may be waiting for a transaction left open in it.
	return errors.Join(err, closeWeb(), srv.Close())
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
			if t := s.Tenant(); t != "" {
				fmt.Print(t, "/")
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
		if !strings.HasSuffix(line, ";") || aql.Unfinished(text) {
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
