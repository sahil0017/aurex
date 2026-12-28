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
| Has more tenants than one server can hold | [Tenants on several servers](#tenants-on-several-servers) |
| Must go on when a computer fails | [Several servers](#several-servers) |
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

## Keeping a copy up to date

A backup is one moment. `follow` keeps a second copy current for as long as it runs, on another
disk or another computer.

**On another disk:**

```sh
aurex-cli -db ./mydb follow /Volumes/spare/mydb
```

**On another computer:** the server must [listen on the network](#over-a-network). On its computer, make
a token for this:

```sh
aurex-cli -db ./mydb -c 'CREATE TOKEN TO COPY'
```

On the other one, use the address that it gives, with the server's name in place of `localhost`:

```sh
aurex-cli -db 'aurex://copy:...' follow ./mydb-copy
```

It copies everything once, and then each change as it is saved. `INSPECT COPIES` on the server
shows who follows and how far behind they are.

**The copy can be read** while it follows, like any database on that computer:

```sh
aurex-cli -db ./mydb-copy -c 'RECALL *'
```

Clients, `pipe`, `mcp` and the shell work too. Add `-listen :7878` or `-web localhost:7879` before
`follow` to serve it on the network or in a browser, with the same tokens as the original. Queries see
one state of the original, a moment old. Changes are refused, and so is `BEGIN`.

**If the original is lost**, stop `follow`, turn the copy into a database, and serve it:

```sh
aurex-cli -db ./mydb-copy promote
aurex-cli -db ./mydb-copy -listen :7878 serve
```

Agents, tokens and the certificate are part of the copy, so clients only need the new server's name.

- **The last moment can be missing**, unless [changes wait for the copy](#losing-nothing). A change is
  saved on the original first, and reaches the copy just after. For a planned move, stop
  writing and wait until `INSPECT COPIES` says `up to date`.
- **You decide when to switch.** Nothing does it by itself. Do not go on writing to the original
  after `promote`, as the two would then differ for good.
- **A copy goes on answering when the original is away.** `INSPECT COPIES` on the copy says whether it
  is connected, and as of when it is.
- **It is not a backup.** A record deleted by mistake is deleted from the copy too. Keep
  [backups](#backups) as well.
- **Interruptions do no harm.** It connects again by itself, compares, and gets only what differs.
  That reads both files once. It also repairs damaged pages of the copy.
- **If the server is stopped, `follow` waits for one** and does not start another. A program that
  uses the database without a server makes changes that arrive once there is a server again.
- **The token gives away everything**, including what other tokens and tenants protect. It can do
  nothing else. `REVOKE TOKENS TO COPY` cancels it.
- An encrypted database needs a key for its copy: `-key-file FILE`, which can be a different one.
  Without one, `follow` refuses.
- To run `compact` on a local database, stop `follow` and the server first.

### Losing nothing

```sh
aurex-cli -db ./mydb -listen :7878 -copies 1 serve
```

With `-copies 1`, a change is answered as saved only once a copy has saved it too. If the original
is then lost, that copy has everything that was answered. With `-copies 2`, two copies have it, so
one of them can be lost as well. There are two new errors:

| The error says | Is the change saved? | What to do |
|---|---|---|
| `nothing was saved, as too few copies are connected` | No | Run it again once a copy is back |
| `this was saved here, but too few copies confirmed it in time` | Yes, here | Do not run it again. The copies get it when they connect |

- **Without its copies, the database can only be read.** To go on writing with one copy away, run two
  and ask for one.
- **Each change takes longer**, by the way to the copy and back and its disk. Changes made at the same
  time share that.
- **Others can see a change just before it is confirmed.** If the original is lost at that moment, they
  have seen something that the copy does not have.
- Make the token with `CREATE TOKEN TO COPY` before you start the server with `-copies`, as that is a
  change too.
- With more than one copy, promote the one that `INSPECT COPIES` last showed as the furthest along.

## Several servers

With three servers, any one of them can fail and the others go on by themselves, within a few seconds and
without losing anything that was answered as saved. With five, any two can. Each has a copy of the
whole database. One leads and takes all changes, and the others choose another if it is lost.

**1. On the server that has the database**, stop whatever uses it. Name all servers as the others and
the clients can reach them, this one first:

```sh
aurex-cli -db ./mydb cluster a.example:7878,b.example:7878,c.example:7878
```

**2. On each of the others**, run the command that this prints for it. It holds a secret, so treat it
like a password:

```sh
aurex-cli -db ./mydb join 'aurex://cluster:...'
```

**3. On every server**, run this, and have it started again after a restart of the computer:

```sh
aurex-cli -db ./mydb serve
```

**4. Give clients all the addresses.** `CREATE TOKEN` on the leader does so by itself:

```
aurex://app:TOKEN@a.example:7878,b.example:7878,c.example:7878?cert=...
```

The Go, Python and Node clients and `aurex-cli` find the one that leads. If a server is lost, the
connection to it ends with an error, and connecting again finds the next leader. As after any lost
connection, the last statement may or may not have been saved.

- **More than half must be there.** With one of three servers left, the database can only be read.
- **Until all have received the database once**, losing one may stop the others too. `INSPECT COPIES`
  on the leader shows who has it.
- **Each change takes longer**, by the way to the nearest other server and its disk.
- **The others can be read**, with `-db` and their folder or their address alone, and are a moment
  behind. A leader that has been cut off can also answer with old data, for up to about 5 seconds.
- **The error `saved here, but too few copies confirmed it in time`** means here that the change may
  be kept or lost, depending on who leads next. Look before you run it again.
- **A server that lost its disk** joins again with an empty folder and the same command. Do this only while
  all the others are connected, as what it had confirmed is gone.
- **Do not run the same `join` command on two computers**, and do not restore a backup into one
  server's folder.
- To take a folder out of the cluster, for example if the other servers are lost for good, stop its server
  and use `promote`. Make sure that the others never run again.
- The servers are fixed when the cluster is made. To change them, `promote` one and begin again.
- `-web`, `-copies` and `-idle` do not work with a cluster.

## Tenants on several servers

[Tenants](aql.md#tenants) can be spread over several databases, each on its own server or cluster. One
database has the list of them, and the others are its shards.

**1. On the shard**, which [listens on the network](#over-a-network), make a token for this:

```sh
aurex-cli -db ./shard -c 'CREATE TOKEN TO HOST TENANTS'
```

**2. In the first database**, add the shard with the address that this gives. Put the server's name in
place of `localhost`. Then create tenants on it:

```sql
ADD SHARD eu AT "aurex://host:...@eu.example:7878?cert=...";
CREATE TENANT acme ON eu;
```

**3. Use the tenant** as if it were in the first database:

```sh
aurex-cli -db ./mydb -tenant acme -c 'CREATE TOKEN FOR user'
```

The address that this gives has the shard's own servers, so the tenant's programs connect straight to
them and do not need the first server. A client that comes to the first server with such a token is passed on, in any
language and without knowing it.

- **Everything within a tenant works as before**, with joins, transactions and `WHY`. Nothing reaches
  across tenants, wherever they are.
- **If a shard is away**, its tenants are too, and all others go on. Make it a [cluster](#several-servers) to avoid
  that. If the first server is away, tenants on shards can still be used with their own addresses.
- **Each database has its own backups and encryption key.** A backup of the first one has only
  the list of tenants on shards, and the tokens for them.
- **One tenant must fit on one server**, and an existing tenant cannot be moved to a shard yet.
- If making a tenant is interrupted, run it again. It finds what is there.
- The web page opens tenants only on the server that has them.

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
