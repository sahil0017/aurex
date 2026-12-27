# Using AUREX in your projects

A database is a folder. One process opens it and serves it; everything else connects
through the socket file `aurex.sock` in that folder. There is no host, port, user name
or password: whoever can access the folder can use the database. Give each project its
own database.

| Your project | Use |
|---|---|
| Runs on this computer | [A local server](#on-this-computer) |
| Runs in Docker | [A container and a shared volume](#in-docker) |
| Is a single Go program | [The database inside the program](#inside-a-go-program), with no server |
| Is an AI agent | [MCP](agentic.md#connecting-an-ai-agent) |

It cannot yet be reached from another computer.

## On this computer

Install the command once. This needs Go 1.27 or later, and puts it in `~/go/bin`, which
must be on your `PATH`:

```sh
go install github.com/sahil0017/aurex/cmd/aurex-cli@latest
```

Then, in a project:

```sh
aurex-cli -db ./mydb serve      # leave it running; creates the database if needed
aurex-cli -db ./mydb            # a shell, in another terminal
```

Add the database folder to the project's `.gitignore`. Keep its path short: the full
path of the socket can have at most about 100 characters.

## Clients

Each client is one file without dependencies. Copy it into the project.

**Python** ([aurex.py](../clients/python/aurex.py)):

```python
import aurex

with aurex.connect("./mydb") as db:
    db.execute("CREATE COLLECTION users WITH SCHEMA {id: INT PRIMARY KEY, name: TEXT}")
    db.execute("INSERT INTO users {id: $1, name: $2}", 1, "Ann")
    db.rows("FIND RECORDS IN users WHERE name = $1", "Ann")   # [{'id': 1, 'name': 'Ann'}]
```

**Node** ([aurex.mjs](../clients/node/aurex.mjs)):

```js
import { connect } from "./aurex.mjs";

const db = await connect("./mydb");
await db.rows("FIND RECORDS IN users WHERE name = $1", "Ann");   // [{ id: 1, name: 'Ann' }]
db.close();
```

**Go**: run `go get github.com/sahil0017/aurex@latest`, then

```go
db, err := local.Dial("./mydb", "user", false) // import "github.com/sahil0017/aurex/server/local"
results, err := db.Exec(`FIND RECORDS IN users WHERE name = $1`, "Ann")
```

Pass values as `$1` parameters, never by joining text. A connection is one session, so
use a separate one for each transaction that runs at the same time.

**Any other language** needs only a Unix socket and JSON. Send one line per request and
read one line per reply:

```
{"Agent":"user","Locked":false}
{"AQL":"FIND RECORDS IN users WHERE name = $1","Args":{"1":"Ann"}}
```

A reply has `Results` (each with any of `message`, `columns`, `rows`, `notices`), `Error`,
`Agent`, `Branch` and `InTransaction`.

## Inside a Go program

```go
db, err := aurex.Open("mydb", aurex.Options{})
s, err := db.Session("user", false)
results, err := s.Exec(`RECALL *`)
```

Nothing else can open the database while the program runs.

## In Docker

The image is for Intel and ARM. For each project:

```sh
docker run -d --name mydb --restart unless-stopped -v mydb:/data ghcr.io/sahil0017/aurex
docker exec -it mydb aurex-cli -db /data                      # shell
docker exec mydb aurex-cli -db /data -c 'INSPECT DATABASE'    # one command
```

A project's own container connects by mounting the same volume:

```sh
docker run -v mydb:/data myapp      # in the app: aurex.connect("/data")
```

To build the image yourself, run `docker build -t aurex .` in a copy of this repository.

Your app must run as root or as user id 1000, because only the owner can use the socket.
Start the AUREX container first, so that it creates the volume.

- **Use a named volume, not a folder on the Mac.** The socket cannot be created in a Mac
  folder, so the server refuses to start there.
- **Programs on the Mac cannot connect to a database in Docker**, and neither can the
  macOS app. Use a local server for those. An AI agent can, by running the client in the
  container: `docker exec -i mydb aurex-cli -db /data -agent NAME mcp`.
- **The data outlives the container.** `docker volume rm mydb` deletes it.

To back up a database, stop its container first:

```sh
docker stop mydb
docker run --rm -v mydb:/data:ro alpine:3 tar czf - -C /data . > mydb.tgz
docker start mydb
```
