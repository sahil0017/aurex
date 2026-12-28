# Using AUREX in your projects

A database is a folder. One process opens it and serves it, and everything else connects
to that. On the same computer they use the socket file `aurex.sock` in the folder, and
whoever can access the folder can use the database. From elsewhere they log in over the
network. Give each project its own database.

| Your project | Use |
|---|---|
| Runs on this computer | [A client, which starts a server when needed](#on-this-computer) |
| Is in a language without a client | [`pipe`](#any-other-language), from any language |
| Runs in Docker, or connects to a database in Docker | [A container](#in-docker) |
| Runs on another computer | [The network](#over-a-network) |
| Is a single Go program | [The database inside the program](#inside-a-go-program), with no server |
| Is an AI agent | [MCP](agentic.md#connecting-an-ai-agent) |

## On this computer

Install the command once. This needs Go 1.27 or later, and puts it in `~/go/bin`, which
must be on your `PATH`:

```sh
go install github.com/sahil0017/aurex/cmd/aurex-cli@latest
```

Then connect from [Python or Node](#clients), or from [any other language](#any-other-language).
There is no server to look after. The first program to connect starts one in the background,
which creates the database if needed, and the others share it. It stops when nothing has used
it for a minute.

```sh
aurex-cli -db ./mydb            # a shell
aurex-cli -db ./mydb serve      # a server that stays until you stop it
```

A database can be opened by one process, so `compact`, or a Go program with the database inside
it, has to wait until the server has stopped.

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

Both look for `aurex-cli` on your `PATH`, or where `AUREX_CLI` says it is.

**Go**: start a server with `aurex-cli -db ./mydb start` or `serve`, run `go get github.com/sahil0017/aurex@latest`, then

```go
db, err := local.Dial("./mydb", "user", false) // import "github.com/sahil0017/aurex/server/local"
results, err := db.Exec(`FIND RECORDS IN users WHERE name = $1`, "Ann")
```

Pass values as `$1` parameters, never by joining text. A connection is one session, so
use a separate one for each transaction that runs at the same time.

## Any other language

If it can start a program and read and write JSON, it can use AUREX. Start this, and keep it
running while you use the database:

```sh
aurex-cli -db ./mydb pipe
```

Write one line per request to its input, and read one line per reply from its output:

```
{"AQL":"FIND RECORDS IN users WHERE name = $1","Args":{"1":"Ann"}}
```

For example, in Ruby:

```ruby
require "json"
require "open3"

to, from = Open3.popen2("aurex-cli", "-db", "./mydb", "pipe")
to.puts JSON.generate(AQL: "REMEMBER acme.ceo = $1; RECALL acme", Args: { "1" => "Ann" })
to.flush
reply = JSON.parse(from.gets)
raise reply["Error"] unless reply["Error"].empty?
p reply["Results"].last["rows"]
to.close
```

In Java:

```java
var aurex = new ProcessBuilder("aurex-cli", "-db", "./mydb", "pipe")
    .redirectError(ProcessBuilder.Redirect.INHERIT).start();
try (var to = aurex.outputWriter(); var from = aurex.inputReader()) {
    to.write("{\"AQL\":\"RECALL $1\",\"Args\":{\"1\":\"acme\"}}\n"); // use a JSON library for real values
    to.flush();
    System.out.println(from.readLine());
}
```

- **Flush after each request.** Most languages otherwise hold the line back, and both sides wait.
- **Each `pipe` is one session.** Closing its input ends it and rolls back an open transaction.
- **It can act as an agent:** `-agent NAME` locks it to that one.
- **It works [over a network](#over-a-network) too.** Give `-db` the address, or set `AUREX_URL`,
  and it takes care of the encryption.

A reply has `Results` (each with any of `message`, `columns`, `rows`, `notices`), `Error`,
`Agent`, `Branch` and `InTransaction`. `Error` is empty if all went well.

Without `aurex-cli` on the computer, connect to the Unix socket `aurex.sock` in the database folder
of a running server. The lines are the same, after a first one that says who you are, which has a
reply too:

```
{"Agent":"user","Locked":false}
```

## Over a network

Start the server with an address to listen at:

```sh
aurex-cli -db ./mydb -listen :7878 serve
```

Then, on the server's computer, make a token for each project:

```sh
aurex-cli -db ./mydb -c 'REGISTER AGENT shop; CREATE TOKEN FOR shop'
```

This gives an address with everything that is needed to connect:

```
aurex://shop:aurex_...@localhost:7878?cert=...
        agent  token   server         proves that it is your server
```

Replace `localhost` by the server's name, and use the address wherever a folder is expected.
Or keep it in `AUREX_URL`, where the clients find it:

```python
db = aurex.connect()
```

```js
const db = await connect();
```

```go
db, err := local.DialNetwork(os.Getenv("AUREX_URL"))
```

```sh
export AUREX_URL='aurex://...'
aurex-cli -c 'RECALL *'      # or a shell, or mcp for an AI agent
```

If your settings are kept separately, Python and Node take the parts instead:

```python
db = aurex.connect(host="db.example.com", user="shop", token=token, cert=cert)
```

```js
const db = await connect({ host: "db.example.com", user: "shop", token, cert });
```

- **The agent and the token must belong together**, or the login is refused. Addresses from
  before 0.8, with only the token, still work. Copies of the Python and Node clients from before
  then cannot read the new ones, so copy the files again.
- **The address is a password.** It contains the token, so keep it out of your code. It is
  shown only once. `REVOKE TOKENS FOR shop` cancels it.
- **A session can act only as the token's agent.** Register it as `SANDBOXED` to let it
  write only to its own branches. `LIMIT AGENT` [holds it back](aql.md#access).
- **Everything is encrypted**, and `cert` makes sure that it is your server that answers.
- Keep the port off the open internet. See [Security](../SECURITY.md).

In another language, use [`pipe`](#any-other-language). To do without it, connect with TLS 1.3, check that the SHA-256 of the server's
certificate is `cert`, and send `{"Agent":"shop","Token":"..."}` as the first line. The rest is the same.

## In a browser

```sh
aurex-cli -db ./mydb -web localhost:7879 serve
aurex-cli -db ./mydb -c 'CREATE TOKEN FOR user'      # in another terminal
```

Open <http://localhost:7879> and paste the token. The Docker image serves the page
[as well](#in-docker). It works like other database tools:

- **The tree at the left** has tables with their columns, views, knowledge and the server. What you
  open gets a tab.
- **In a table,** double-click a cell to change it, and add or delete rows. Nothing is saved until
  you press **Save**, which saves everything together or nothing. **Structure** adds and removes
  columns and indexes.
- **In a query,** ⌘↩ or Ctrl+↩ runs AQL or SQL. Results sort by a click on a heading, and can be
  exported as CSV or JSON.
- **Under Knowledge** you can see why a claim is believed, and settle what is disputed or stale.

What to know about it:

- **You can do what the token's agent can do.** For someone who should only look, register an
  agent and [limit it](aql.md#access).
- **It answers only to `localhost`**, as the page is not encrypted. To use it from another
  computer, make a tunnel: `ssh -L 7879:localhost:7879 server`.
- **A transaction left open is rolled back** after 30 seconds without activity, as anywhere else.
  The page says so.
- Log in again after 12 hours without use, or after the server restarts.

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

It also listens on port 7878, where nobody can log in until you
[create a token](#over-a-network):

- **From a program on your computer,** add `-p 127.0.0.1:7878:7878` to `docker run`. The
  address from `CREATE TOKEN` then works as it is.
- **From a browser on your computer,** add `-p 127.0.0.1:7879:7879`, and see
  [In a browser](#in-a-browser). Keep the `127.0.0.1`, as without it your network could reach the
  port, where nothing is encrypted.
- **From another container,** put both on one network (`docker network create mynet`, then
  `--network mynet`) and replace `localhost` in the address by the container's name, `mydb`.

A container can also mount the same volume and use the socket, without a token:

```sh
docker run -v mydb:/data myapp      # in the app: aurex.connect("/data")
```

To build the image yourself, run `docker build -t aurex .` in a copy of this repository.

Such an app must run as root or as user id 1000, because only the owner can use the
socket. Start the AUREX container first, so that it creates the volume.

- **Use a named volume, not a folder on the Mac.** The socket cannot be created in a Mac
  folder, so the server refuses to start there.
- **The macOS app cannot open a database in Docker.** It uses only the socket. Use the page instead.
- **The data outlives the container.** `docker volume rm mydb` deletes it.

## Backups

This copies a database while it is in use:

```sh
aurex-cli -db ./mydb backup ./mydb-monday
```

The copy is a database like any other. To restore it, stop the server and put the copy in
the place of the original. Clients keep working, as their tokens are part of the copy.

In Docker:

```sh
docker exec mydb aurex-cli -db /data backup /tmp/copy
docker cp mydb:/tmp/copy ./mydb-monday
docker exec mydb rm -r /tmp/copy
```

## Encryption

```sh
aurex-cli keygen mydb.key
aurex-cli -db ./mydb -key-file mydb.key serve
```

A new database that is given a key is encrypted. From then on the server needs the key each
time. Clients do not. `AUREX_KEY_FILE` can name the file instead.

**Without the key the data is lost**, and nobody can recover it. Keep a copy of the key,
but not next to the backups, which are encrypted with it too.

To encrypt an existing database, or change its key, stop the server and make a copy:

```sh
aurex-cli -db ./mydb -new-key-file mydb.key backup ./mydb-encrypted
```

For Docker, mount the key and name it:
`-v "$PWD/mydb.key:/run/key:ro" -e AUREX_KEY_FILE=/run/key`. The file must be readable by
user id 1000.
