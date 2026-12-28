# AUREX

![When a fact is revised, AUREX marks the conclusion and the decision that rest on it as stale](https://raw.githubusercontent.com/sahil0017/aurex/main/docs/images/banner.png)

**A database for AI agents.** Most databases store what was written. AUREX also tracks
*why it was believed, and whether it still can be*.

An agent saves a conclusion along with the evidence and reasoning behind it. If a figure
it relied on changes later, AUREX marks the conclusion, and every decision built on it, as
stale. No agent has to remember to check.

> **Early preview.** The file format may still change, so keep backups.

## What it does

| | |
|---|---|
| **Knowledge with evidence** | Claims have a kind, source, confidence, evidence and period of validity |
| **Automatic staleness** | When a claim or record changes, everything that rests on it is marked |
| **Explanations** | `WHY` shows what a claim rests on, and `IMPACT` what rests on it |
| **Looking back** | `AS OF` shows what was known at a time, or when a decision was made |
| **Contradictions** | Two different values for the same thing are marked as disputed |
| **Trust** | Sources lose trust when their claims prove wrong |
| **Branches** | Try ideas in isolation, with claims and records, then merge with checks for conflicts |
| **Tasks** | Checkpoints saved in one step with what was learned, and a queue with priorities, dependencies, schedules and retries |
| **Typed records** | Collections with schemas, references, indexes, joins, totals and `EXPLAIN` |
| **SQL** | [Joins, subqueries, `WITH`, window functions, views and triggers](https://github.com/sahil0017/aurex/blob/main/docs/sql.md), over records, knowledge, relations and tasks |
| **Search** | By words, by meaning (with a model in Ollama, or your own embeddings), or both |
| **Relations** | Follow connections between things, and find paths |
| **Safe to share** | Tokens and TLS on the network, limits for each agent, encryption on disk |
| **Durable** | Crash-safe transactions, tested by simulating a power cut at every disk operation |
| **Several servers** | Optional: [copies, failover, and tenants spread over servers](https://github.com/sahil0017/aurex/blob/main/docs/connecting.md#several-servers) |

One small program written in Go, with no other dependencies. You query it in **AQL**, its
own language.

**A good fit for** agent memory, research assistants, and local tools that must explain their
conclusions. **Use something else for** tools that connect as if to PostgreSQL.

## Quick start

```sh
docker run -d --name mydb --restart unless-stopped -p 127.0.0.1:7879:7879 -v mydb:/data sahil0012/aurex
docker exec -it mydb aurex-cli -db /data
```

The second command opens a shell. End statements with `;`, type `HELP;` for the language and
`exit` to leave. To run one statement without the shell:

```sh
docker exec mydb aurex-cli -db /data -c 'INSPECT DATABASE'
```

## Use it in a browser

Make a token, open <http://localhost:7879> and paste it there:

```sh
docker exec mydb aurex-cli -db /data -c 'CREATE TOKEN FOR user'
```

Run AQL and SQL, edit tables, see why a claim is believed, and settle what is disputed or stale.
The page works only in a browser on the same computer, so keep the `127.0.0.1` in
`-p 127.0.0.1:7879:7879`. Port taken? Use another, such as `-p 127.0.0.1:8080:7879`.

## Inside AUREX

The drawings are simplified. [Architecture](https://github.com/sahil0017/aurex/blob/main/docs/ARCHITECTURE.md)
has the details.

### A write survives a power cut

AUREX answers only once a change is in the log on disk. After a crash, it replays the log.

![A change goes to a private copy of a page in memory, then to a log that is synced to disk, and only then does AUREX answer. After a power cut the log is replayed, so everything answered as saved is still there](https://raw.githubusercontent.com/sahil0017/aurex/main/docs/images/write.gif)

### A conclusion becomes stale

Each claim remembers the revision of what it was based on. A mismatch means it is stale, so nothing
has to be updated and nothing can be missed.

![Each claim remembers which revision of its premise it used. When the premise gets a new revision, the claim that used the old one is stale, and so is the decision based on it](https://raw.githubusercontent.com/sahil0017/aurex/main/docs/images/stale.gif)

### A query finds its record

A key or an index leads straight to the right page. Without one, AUREX reads the whole collection,
and `EXPLAIN` suggests an index.

![A search by id reads three pages of a tree: the top, one in the middle and one at the bottom. A search without a key or an index reads every page at the bottom](https://raw.githubusercontent.com/sahil0017/aurex/main/docs/images/find.gif)

### Writers share a disk sync

Changes that arrive while the disk is busy are saved together. That is why many writers at once are
much faster than one.

![While one change is being synced to disk, other writers wait together, and then all go to disk in the next sync](https://raw.githubusercontent.com/sahil0017/aurex/main/docs/images/sync.gif)

## Tutorial

Run these in order in the shell, on a new database. Claims get ids such as `k1`. Numbers can
be skipped, so if yours differ, use the ones that AUREX prints.

### 1. Save knowledge

A claim is a subject, an attribute and a value. A `FACT` needs evidence. A claim can be
derived from others, and a decision rests on claims.

```sql
REMEMBER acme.revenue_growth = 0.20 AS FACT SOURCE "annual report" EVIDENCE "p. 12";
REMEMBER acme.market = "expanding" DERIVED FROM k1 CONFIDENCE 0.8;
DECIDE "Enter the Acme market" BECAUSE k2;
RECALL acme;
```

```text
remembered k1: acme.revenue_growth = 0.2 (fact, confidence 0.95)
remembered k2: acme.market = "expanding" (inference, confidence 0.76)
recorded k3: DECISION "Enter the Acme market" (decision, confidence 0.76)
ID  CLAIM                      KIND       CONFIDENCE  STATE   SOURCE         EVIDENCE
k1  acme.revenue_growth = 0.2  fact       0.95        active  annual report  p. 12
k2  acme.market = "expanding"  inference  0.76        active  agent:user
2 claims
```

The confidence of `k2` is 0.8 × 0.95: a conclusion is never surer than what it rests on.

### 2. Change a fact, and see what falls

```sql
REVISE k1 TO 0.05 BECAUSE "restated accounts";
WHY k3;
```

```text
revised k1: acme.revenue_growth = 0.05 (fact, confidence 0.95)
note: now stale: k2, k3
ID      CLAIM                             KIND       CONFIDENCE  STATE                  SOURCE         EVIDENCE
k3      DECISION "Enter the Acme market"  decision   0.76        stale: k2 is stale     agent:user
  k2    acme.market = "expanding"         inference  0.76        stale: k1 was revised  agent:user
    k1  acme.revenue_growth = 0.05        fact       0.95        active                 annual report  p. 12
```

What was believed when the decision was made?

```sql
RECALL acme.revenue_growth AS OF k3;
```

```text
ID  CLAIM                      KIND  CONFIDENCE  STATE   SOURCE         EVIDENCE
k1  acme.revenue_growth = 0.2  fact  0.95        active  annual report  p. 12
1 claim
```

`HISTORY k1;` lists every version. Once you have checked a stale claim, `VALIDATE k2;` accepts
it again.

### 3. Settle a contradiction

```sql
REMEMBER acme.ceo = "J. Doe" SOURCE "website" CONFIDENCE 0.6;
REMEMBER acme.ceo = "R. Roe" SOURCE "press release" CONFIDENCE 0.9;
INSPECT CONFLICTS;
```

```text
remembered k5: acme.ceo = "J. Doe" (observation, confidence 0.60)
remembered k6: acme.ceo = "R. Roe" (observation, confidence 0.90)
note: k6 is disputed: contradicted by k5
ID  CLAIM                KIND         CONFIDENCE  STATE                         SOURCE
k5  acme.ceo = "J. Doe"  observation  0.6         disputed: contradicted by k6  website
k6  acme.ceo = "R. Roe"  observation  0.9         disputed: contradicted by k5  press release
2 claims
```

```sql
RECONCILE acme.ceo PREFER k6 BECAUSE "newer";
```

Use `HAS` instead of `=` when many values can be true at once:
`REMEMBER acme.product HAS "anvils";`

### 4. Search

By words, and by conditions:

```sql
RECALL * MATCHING "press ceo" LIMIT 5;
RECALL * WHERE confidence >= 0.5 AND source = "press release";
```

By meaning. If [Ollama](https://ollama.com) runs on your computer, get a small model with
`ollama pull all-minilm`, and name it once. Then search with plain text:

```sql
EMBED WITH "all-minilm" AT "http://host.docker.internal:11434";
RECALL * NEAR "who runs the company?" LIMIT 3;
```

Or give embeddings of your own. Use one way or the other in a database, since embeddings from
different models cannot be compared. These have three numbers to keep the example short; real
ones have hundreds:

```sql
REMEMBER acme.mood = "customers are leaving" EMBEDDING [0.9, 0.1, 0.0];
REMEMBER bolt.mood = "customers are happy" EMBEDDING [0.1, 0.9, 0.0];
RECALL * NEAR [0.8, 0.2, 0.0] LIMIT 1;
```

```text
remembered k8: acme.mood = "customers are leaving" (observation, confidence 0.80)
remembered k9: bolt.mood = "customers are happy" (observation, confidence 0.80)
ID  CLAIM                                KIND         CONFIDENCE  STATE   SOURCE
k8  acme.mood = "customers are leaving"  observation  0.8         active  agent:user
1 claim
note: 5 claims could not be compared, having no embedding
```

With 10,000 embeddings or more, `APPROXIMATE` makes this quicker, but it may miss some claims:
`RECALL * NEAR "who runs the company?" APPROXIMATE LIMIT 3;`. In
[our test](https://github.com/sahil0017/aurex/blob/main/docs/decisions.md#21-one-store-many-routes)
with 37,000 sentences it took 6 ms instead of 60 ms, and found 95% of the true ten nearest.

### 5. Records

For ordinary data, create collections with a schema:

```sql
CREATE COLLECTION customers WITH SCHEMA {
  id: INT PRIMARY KEY, name: TEXT NOT NULL, region: TEXT, tier: INT };
CREATE COLLECTION orders WITH SCHEMA {
  id: INT PRIMARY KEY, customer: INT REFERENCES customers ON REMOVE CASCADE,
  total: INT, paid: BOOL };

INSERT INTO customers
  { id: 1, name: "Acme", region: "EU", tier: 1 },
  { id: 2, name: "Bolt", region: "US", tier: 2 },
  { id: 3, name: "Core", region: "EU", tier: 2 };
INSERT INTO orders
  { id: 100, customer: 1, total: 250, paid: TRUE },
  { id: 101, customer: 1, total: 400, paid: TRUE },
  { id: 102, customer: 2, total: 90, paid: FALSE },
  { id: 103, customer: 3, total: 700, paid: TRUE };

UPDATE orders SET paid = TRUE WHERE id = 102;
```

Follow a reference with a dot, which is shorter than writing a join:

```sql
FIND id, customer.name, total IN orders
  WHERE customer.region = "EU" ORDER BY total DESC;
```

```text
ID   CUSTOMER.NAME  TOTAL
103  Core           700
101  Acme           400
100  Acme           250
3 records
```

Totals and groups:

```sql
FIND customer.name, COUNT(*) AS orders, SUM(total) AS sales IN orders
  GROUP BY customer.name HAVING sales > 100 ORDER BY sales DESC;
```

```text
CUSTOMER.NAME  ORDERS  SALES
Core           1       700
Acme           2       650
2 records
```

### 6. Indexes and EXPLAIN

```sql
CREATE INDEX by_region ON customers (region);
EXPLAIN FIND RECORDS IN customers WHERE region = "EU";
```

```text
created index by_region on customers
STEP                                                      ESTIMATED
1. look up customers by index by_region: region = "EU"    2
2. read those records, keeping those where region = "EU"
```

`EXPLAIN ANALYZE` also runs the query and times each step. If an index would help, it suggests
one.

### 7. Knowledge that rests on records

```sql
REMEMBER acme.health = "good" DERIVED FROM customers(1);
UPDATE customers SET tier = 3 WHERE id = 1;
```

```text
remembered k10: acme.health = "good" (inference, confidence 0.60)
updated 1 record
note: now stale: k10
```

### 8. Branches

Try an idea without touching what others see:

```sql
BRANCH what_if;
REMEMBER bolt.plan = "expand to the EU" AS HYPOTHESIS;
INSPECT MERGE what_if;
MERGE what_if;
```

A merge stops, changing nothing, if the two sides contradict each other, or if the branch
reasoned from something that has since changed. `DISCARD BRANCH name;` drops a branch.

### 9. Tasks that survive a crash

```sql
ASSIGN TASK "Read the Acme filings" TO user;
```

```text
assigned t14 to user
```

Use the id it prints:

```sql
RESUME t14;
BEGIN;
REMEMBER acme.staff = 1200 SOURCE "filing, page 9";
CHECKPOINT t14 STATE "finished page 9";
COMMIT;
```

The finding and the progress are saved together or not at all. After a crash, `RESUME` returns
the last checkpoint and shuts out the earlier worker. Finish with
`COMPLETE t14 RESULT "done";`.

Tasks can also be a queue for many workers, who each ask for the next:

```sql
ASSIGN TASK "collect" TO ANYONE PRIORITY 5 LEASE 5 MINUTES RETRIES 2;
ASSIGN TASK "summarise" TO ANYONE AFTER t15;
NEXT TASK;
```

If a worker stops for longer than its lease, another goes on from its last checkpoint.
`FAIL TASK`, `ALTER TASK … TO agent`, `CANCEL TASK` and `HISTORY t15` do the rest.

### 10. Relations

```sql
CONNECT acme TO bolt AS supplies;
CONNECT bolt TO core AS supplies;
TRACE FROM acme VIA supplies DEPTH 2;
PATH FROM acme TO core;
```

The [AQL reference](https://github.com/sahil0017/aurex/blob/main/docs/aql.md) has everything
else.

## More tutorials

Step by step, with everything you need to run them:

| Tutorial | What you learn |
|---|---|
| [AQL in ten steps](https://github.com/sahil0017/aurex/blob/main/docs/tutorials/1-aql.md) | Knowledge, staleness, search, records, branches, tasks and relations |
| [A Python app in Docker](https://github.com/sahil0017/aurex/blob/main/docs/tutorials/2-python-app.md) | A small shop with transactions and error handling |
| [An agent you can review](https://github.com/sahil0017/aurex/blob/main/docs/tutorials/3-review-an-agent.md) | A sandboxed agent, a merge with a contradiction, and trust in sources |
| [A worker that survives a crash](https://github.com/sahil0017/aurex/blob/main/docs/tutorials/4-crash-safe-worker.md) | Findings and progress saved together |
| [Search by meaning](https://github.com/sahil0017/aurex/blob/main/docs/tutorials/5-search-by-meaning.md) | Plain text through a local model, or your own embeddings |
| [Protect your data](https://github.com/sahil0017/aurex/blob/main/docs/tutorials/6-protect-your-data.md) | Schemas, unique values, references and transactions |

## AQL at a glance

| To | Write |
|---|---|
| Save, change or withdraw a claim | `REMEMBER a.b = 1` · `REVISE k1 TO 2` · `INVALIDATE k1` |
| Read claims | `RECALL a` · `RECALL a.b` · `RECALL * WHERE confidence > 0.5` |
| Search by meaning | `RECALL * NEAR "x"` · `RECALL * NEAR "x" APPROXIMATE` |
| Fit a prompt | `RECALL a BUDGET 500 TOKENS` |
| Understand | `WHY k1` · `IMPACT k1` · `HISTORY k1` |
| Look back | `RECALL a AS OF "2026-06-30"` · `RECALL a AS OF k3` |
| Decide or confirm | `DECIDE "x" BECAUSE k1` · `CONFIRM k1` · `VALIDATE k2` |
| Records | `INSERT INTO` · `FIND … IN` · `UPDATE … SET` · `REMOVE FROM` |
| Records with SQL | `SELECT … FROM … JOIN … ON … WHERE …` |
| Find missing indexes | `INSPECT ADVICE` · `EXPLAIN ANALYZE SELECT …` |
| Several changes at once | `BEGIN; …; COMMIT` · `BEGIN CONCURRENT; …; COMMIT` |
| Branches | `BRANCH x` · `USE BRANCH main` · `MERGE x` · `DISCARD BRANCH x` |
| Look around | `INSPECT COLLECTIONS`, `TASKS`, `AGENTS`, `BRANCHES`, `CONFLICTS` or `SOURCES` |
| Check storage | `INSPECT DATABASE` |

## If something goes wrong

| Message | What to do |
|---|---|
| `permission denied` on `aurex.sock` | Run your app as root or user id 1000 |
| `No such file or directory` when connecting | Start the AUREX container first, and mount the same volume |
| `chmod /data/aurex.sock.new: invalid argument` | Use a named volume (`-v mydb:/data`), not a folder on a Mac |
| `rolled back after 30s without activity` | Keep transactions short: an idle one is undone, so that others can write. One started with `BEGIN CONCURRENT` may wait 10 minutes |
| `others changed what this transaction depends on` | Nothing was saved. Run the whole transaction again |
| `unsupported data format version 2`, `3`, `4` or `5` | A later version has opened this database: 0.3.0 for `2`, 0.4.1 for `3`, 0.5.0 for `4`, 0.7.0 for `5`. Use that version or a later one |
| The browser cannot open the page | Start the container with `-p 127.0.0.1:7879:7879`, and open `localhost`, not the computer's name |
| `has no permission to`, or `has reached its limit` | The agent or tenant is held back. `INSPECT AGENTS` and `INSPECT TENANTS` show how |

## Benchmark

AUREX against SQLite 3.54.1, holding the same data and answering the same questions, with every
commit synced to disk. Median times on an Apple M1 with 8 GB of memory, run directly on macOS and
not in Docker. **Bold** is better by more than 10%.

| Operation | AUREX | SQLite |
|---|---|---|
| Find an order by primary key | **0.004 ms** | 0.005 ms |
| Find 10 orders by an indexed field | **0.014 ms** | 0.017 ms |
| Find 10 orders by the customer's name (join) | 0.016 ms | **0.011 ms** |
| Join 20,000 orders with customers, total by name | **6.9 ms** | 7.9 ms |
| Search 20,000 orders without an index | **0.77 ms** | 0.94 ms |
| Total of 20,000 orders | 1.17 ms | **0.99 ms** |
| Count and total for each of 2,000 customers | **3.1 ms** | 7.4 ms |
| Follow relations 3 deep | **0.011 ms** | 0.043 ms |
| Text search, 1 match | **0.008 ms** | 0.063 ms |
| Text search, best 10 of 100 matches | **0.14 ms** | 0.19 ms |
| Insert or update one order | 4.0 ms | 4.0 ms |
| 50 writers at once | **5,500/s** | 191/s |
| Load 20,000 orders | 120,000/s | 128,000/s |
| Load 10,000 claims (SQLite: rows in a text index) | 95,000/s | **120,000/s** |
| Size on disk, in use | 12.6 MB | **6.6 MB** |
| Size on disk, closed | 4.1 MB | **2.4 MB** |
| Size on disk, after `compact` and `VACUUM` | 3.4 MB | **2.3 MB** |

**In short:** AUREX is quicker at most lookups, at grouping and text search, and much quicker with
many writers. SQLite loads claims faster and takes about half the space, or two thirds
once both are compacted.

Read these with care:

- SQLite's times include about 0.002 ms of Python per call. Without it, the two are level on the
  primary key, and SQLite is further ahead on the join.
- SQLite's 50 writers are Python threads that wait and retry, while AUREX shares one disk sync
  between waiting writers.
- A claim is versioned and judged as well as stored, so it costs more than a text row.
- This is one laptop and a small set of data that fits in memory. SQLite is also far more mature.

To run it yourself, with Go and Python 3 installed, get the source and run `go run ./bench`.

## Connect your app

Mount the same volume in your app's container, and copy in the one-file
[Python](https://github.com/sahil0017/aurex/blob/main/clients/python/aurex.py) or
[Node](https://github.com/sahil0017/aurex/blob/main/clients/node/aurex.mjs) client:

```sh
docker run -v mydb:/data myapp
```

```python
import aurex

with aurex.connect("/data") as db:
    db.execute("REMEMBER $1.ceo = $2 SOURCE $3", "acme", "R. Roe", "press release")
    big = db.rows("FIND id, total IN orders WHERE total > $1", 300)   # list of dicts
```

Pass values as `$1` parameters, and never join them into the text.

In any other language, run `docker exec -i mydb aurex-cli -db /data pipe`, which takes and gives
lines of JSON. For examples, and for Go, see
[Using AUREX in your projects](https://github.com/sahil0017/aurex/blob/main/docs/connecting.md).

- Your app must run as root or user id 1000.
- Use a named volume, as above. A folder on a Mac does not work.
- Programs outside Docker on a Mac cannot connect to a database inside it.

## Connect an AI agent

AUREX has an MCP server built in. Register an agent, then give your MCP client the second
command:

```sh
docker exec mydb aurex-cli -db /data -c 'REGISTER AGENT researcher SANDBOXED'
docker exec -i mydb aurex-cli -db /data -agent researcher mcp
```

For Claude Code:

```sh
claude mcp add aurex -- docker exec -i mydb aurex-cli -db /data -agent researcher mcp
```

A sandboxed agent can read everything, but can change only branches that it created. You review
and merge its work.

## Connect from your computer or another container

The image listens on port 7878, where nobody can log in until you create a token. Start it with
`-p 127.0.0.1:7878:7878`, then:

```sh
docker exec mydb aurex-cli -db /data -c 'REGISTER AGENT shop; CREATE TOKEN FOR shop'
```

This prints an `aurex://` address, once. Give it to a
[client](https://github.com/sahil0017/aurex/blob/main/docs/connecting.md#over-a-network) in place
of the folder. From another container on the same Docker network, replace `localhost` by `mydb`.
The address contains the token, so treat it like a password.

## Permissions and tenants

An agent may do everything until you restrict it:

```sql
REGISTER AGENT support;
REVOKE ALL FROM support;
GRANT READ ON orders TO support;
GRANT READ, WRITE ON KNOWLEDGE TO support;
LIMIT AGENT support TO 600 STATEMENTS PER MINUTE, 5 SECONDS, 100 MB;
```

A tenant is a database within the database, with its own agents, knowledge, records and limits.
Use one for each customer or project:

```sql
CREATE TENANT acme;
LIMIT TENANT acme TO 6000 STATEMENTS PER MINUTE, 30 SECONDS, 2 GB;
USE TENANT acme;
REGISTER AGENT bot;
CREATE TOKEN FOR bot;
```

The token leads into that tenant and nowhere else. More in the
[AQL reference](https://github.com/sahil0017/aurex/blob/main/docs/aql.md#tenants).

## Backups

The database can stay in use:

```sh
docker exec mydb aurex-cli -db /data backup /tmp/copy
docker cp mydb:/tmp/copy ./mydb-monday
docker exec mydb rm -r /tmp/copy
```

`docker volume rm mydb` deletes the data.

To make the file smaller, stop the database first:

```sh
docker stop mydb
docker run --rm -v mydb:/data --entrypoint aurex-cli sahil0012/aurex -db /data compact
docker start mydb
```

**Upgrading from 0.3.0 or earlier:** make a backup first. Once version 0.4.1 has opened a
database, earlier ones refuse it. Run `compact` afterwards to make an older database smaller.

**Version 0.9.0** adds copies that follow a database, failover with three or more servers, and tenants
on several servers. The page in the browser is new, with tabs, filters and editing in the table. 0.8.0
can open the same databases, but do not use it on a copy or a server of a cluster.

**Version 0.8.0** adds `pipe`. New addresses name the agent, and need clients of this version.
Earlier addresses still work. 0.7.2 can open the same databases.

**Version 0.7.2** loads embeddings when it starts, and prepares `NEAR … APPROXIMATE` in the
background, so the first search after a restart no longer waits for that.
0.7.1 can open the same databases.

**Upgrading from 0.6.0 or earlier to 0.7:** make a backup first. It converts the database when it first opens it, and
0.6.0 and earlier then refuse it. Claims take less space; run `compact` afterwards to make the file
smaller. 0.7.0 also adds the page [in a browser](#use-it-in-a-browser). To use it, create the
container again with its port. The data stays in the volume.

**Version 0.6.0** opens databases of 0.5.0 as they are, and 0.5.0 can open them again. It adds
`NEAR … APPROXIMATE`, and very large transactions and recovery after a crash need much less
memory. It also fixes a fault in 0.5.0: inside `BEGIN CONCURRENT`, `PATH` and `TRACE` could
use relations that others had saved since, and miss those of the transaction itself.

**Version 0.5.0** opens databases of 0.4.1 as they are. Once one uses permissions, space limits,
tenants, the task queue, views, triggers, `DEFAULT`, `CHECK` or a primary key of several fields,
0.4.1 refuses it.

**Please leave 0.3.0 and earlier:** when a database is read and written at the same time, they
can in rare cases return old data, and lose changes that are then based on it. The first of the
two causes needs a database bigger than its cache, 32 MB; the second does not. 0.4.1 fixes both.

## Limits

- One process holds a database, and others connect through it. Each tenant must fit on one server.
- SQL has no stored procedures, PostgreSQL programs cannot connect, and general queries work in memory.
- Logins apply to the network. Whoever can run commands in the container can do anything.
- Searching by meaning needs a model in Ollama, or embeddings that you compute.
- Tenants share the turn to write, memory, the encryption key and backups.
- Transactions are saved one after another. `BEGIN CONCURRENT` lets them work at once, and may
  ask to run one again.

## Tags and links

`latest`, and one tag for each version, such as `0.9.0`, for `amd64` and `arm64`. The same images
are at `ghcr.io/sahil0017/aurex`.

[Source](https://github.com/sahil0017/aurex) ·
[Ideas behind it](https://github.com/sahil0017/aurex/blob/main/docs/agentic.md) ·
[Roadmap](https://github.com/sahil0017/aurex/blob/main/docs/roadmap.md) ·
[Report a problem](https://github.com/sahil0017/aurex/issues) · Apache 2.0 license
