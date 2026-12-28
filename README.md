# AUREX

![When a fact is revised, AUREX marks the conclusion and the decision that rest on it as stale](docs/images/banner.png)

AUREX is an embedded database for AI agents and the applications around them. It
stores knowledge along with the reasons for believing it, and notices when those
reasons no longer hold.

```sql
REMEMBER acme.revenue_growth = 0.20 AS FACT SOURCE "annual report" EVIDENCE "p. 12";
REMEMBER acme.market = "expanding" DERIVED FROM k1;
DECIDE "Enter the Acme market" BECAUSE k2;

REVISE k1 TO 0.05 BECAUSE "restated accounts";
-- note: now stale: k2, k3        the conclusion and the decision no longer stand
```

What it does today:

- **Reasoned knowledge:** claims with evidence, sources, confidence and validity.
  Conclusions go stale when their basis changes. `WHY`, `IMPACT` and `AS OF`
  explain, predict and look back.
- **Branches for agents:** work in isolation, then merge with checks for
  contradictions and for reasoning whose basis has moved. Records branch too.
- **Tasks for agents:** checkpoints saved atomically with what was learned, and a queue with
  priorities, dependencies, schedules, retries and a history of who did what.
- **Typed records:** collections with schemas, references, indexes, joins, totals, grouping
  and `EXPLAIN`, in AQL or [SQL](docs/sql.md), with subqueries, window functions, views and triggers.
  One query can combine records with knowledge, relations and tasks.
  Knowledge can rest on a record, and becomes stale when the record changes.
- **Search:** by words, or by meaning with a model in [Ollama](https://ollama.com).
- **AI access:** an MCP server, with sandboxed agents.
- **A web page:** run queries, look through tables, see what is believed and why, and settle
  conflicts, from the Docker image or `aurex-cli`. There is also a macOS app.
- **Durable storage:** crash-safe transactions, tested by cutting power at every
  disk operation. Transactions can work at the same time.
- **Safe to share:** network access with tokens and encrypted connections, limits and
  permissions for each agent, encryption on disk, backups while the database is in use, and a
  [copy that stays up to date](docs/connecting.md#keeping-a-copy-up-to-date) on another disk or computer.
- **Several servers, if you want them:** three or more with a copy each, which
  [go on by themselves](docs/connecting.md#several-servers) when one is lost.
- **Tenants:** separate databases within one, each with its own agents, data and limits. They can be
  [spread over several servers](docs/connecting.md#tenants-on-several-servers).

It is an early version. Each tenant must still fit on one server; see the
[roadmap](docs/roadmap.md). The file format may still change: once this
version has opened a database, 0.6.0 and earlier refuse it.

## Try it

With Docker:

```sh
docker run -d --name mydb -p 127.0.0.1:7878:7878 -p 127.0.0.1:7879:7879 -v mydb:/data sahil0012/aurex
docker exec -it mydb aurex-cli -db /data    # shell; type HELP; for the language
```

[In a browser](docs/connecting.md#in-a-browser), it is at <http://localhost:7879>.

The same image is at `ghcr.io/sahil0017/aurex`.

From source:

Requires Go 1.27 or later, on macOS, Linux or BSD.

```sh
go build -o aurex-cli ./cmd/aurex-cli
./aurex-cli -db ./mydb                      # shell; type HELP; for the language
./aurex-cli -db ./mydb -c 'RECALL *'        # run and exit
./aurex-cli -db ./mydb serve                # share it between several agents and shells
```

On macOS there is also an [app](docs/macos-app.md):

```sh
ui/macos/build.sh && open ui/macos/build/AUREX.app
```

To use it from Python, Node, Go, Docker or [any other language](docs/connecting.md#any-other-language),
see [Using AUREX in your projects](docs/connecting.md).

To connect an AI agent, see
[Connecting an AI agent](docs/agentic.md#connecting-an-ai-agent).

From Go, after `go get github.com/sahil0017/aurex@latest`:

```go
db, err := aurex.Open("mydb", aurex.Options{})
if err != nil {
	return err
}
defer db.Close()

s, err := db.Session("user", false)
if err != nil {
	return err
}
defer s.Close()
results, err := s.Exec(`REMEMBER acme.ceo = "J. Doe" SOURCE "website"; RECALL acme`)
```

Give values that come from outside as parameters. They are never read as AQL:

```go
results, err = s.Exec(`FIND RECORDS IN customers WHERE name = $1`, name)
```

## Test

```sh
go test ./...                # everything, including the crash tests
go test -race -short ./...   # race detector, with fewer crash cases
go test . -run '^$' -bench . # speed
go run ./bench               # compared with SQLite, about a minute
```

## Documentation

- [Knowledge, branches and tasks](docs/agentic.md): the ideas, with an example
- [Tutorials](docs/tutorials/README.md): AQL in ten steps, then complete examples
- [AQL reference](docs/aql.md)
- [SQL](docs/sql.md)
- [The macOS app](docs/macos-app.md)
- [Architecture](docs/ARCHITECTURE.md): how it works and what it guarantees, with animations
- [Storage format](docs/storage-format.md): the bytes on disk
- [Design decisions](docs/decisions.md): what was chosen, and what it costs
- [Roadmap](docs/roadmap.md): what is built and what is not

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md), and [SECURITY.md](SECURITY.md) for reporting
security problems.

## License

[Apache 2.0](LICENSE)
