# Roadmap

Phases follow the original product plan, called the PRD here, but the agentic core was brought forward ahead of
SQL and the optimizer. [decisions.md](decisions.md) explains why.

| Phase | Scope | Status |
|---|---|---|
| 1 | Core storage engine | **Built** |
| 2 | Query engine | **Built**: AQL, typed records, references, secondary indexes, `EXPLAIN`, [advice on indexes](aql.md#indexes), parameters, changing fields, and [SQL](sql.md) with joins, subqueries, `WITH`, window functions, views and triggers. Embeddings have an [approximate index](aql.md#searching-very-many-embeddings), used only when a query allows it |
| 3 | Cognitive database | **Built**: claims, evidence, validity, provenance, recall by keyword and by meaning, and [queries that combine](sql.md#records-together-with-knowledge) records, claims, relations and tasks |
| 4 | Agent transactions | **Built**: identities, branches of knowledge and records, semantic merge, dependency tracking, checkpoint and resume, a [task queue](agentic.md#sharing-work-between-agents) with priorities, dependencies, schedules, retries and history, logins, permissions, tenants, limits on rate, time and space |
| 5 | Distribution: membership, sharding, partitions, Raft, failover | **Built**: [copies](connecting.md#keeping-a-copy-up-to-date) that follow and can be read, commits that wait for them, [failover](connecting.md#several-servers) with Raft, and [sharding by tenant](connecting.md#tenants-on-several-servers). Moving shards is next |
| 6 | Advanced distribution: online split and merge, distributed transactions | Not started |
| 7 | Autonomous intelligence | Not started |

Added beyond the PRD: automatic staleness, `WHY` and `IMPACT`, `AS OF` a decision,
the rule keeping guesses out of facts, learned trust, merge checks for changed
premises, sandboxed agents, fenced tasks, and a [macOS app](macos-app.md).

## PRD v1 acceptance criteria

- [x] Persistent CRUD with crash recovery
- [x] Native AQL parsing and execution (*see [aql.md](aql.md) for what is covered*)
- [x] SQL compatibility for a documented subset (*see [sql.md](sql.md)*)
- [ ] B+ tree and LSM tree indexing (*B+ tree done; an LSM tree is [deliberately not built](decisions.md#21-one-store-many-routes)*)
- [x] MVCC and concurrent transaction correctness (*snapshot reads, and `BEGIN CONCURRENT`, whose transactions run at once and are saved one after another*)
- [x] Knowledge storage with evidence provenance
- [x] Semantic retrieval combined with structured filters
- [x] Agent branching and checkpoint recovery
- [ ] At least three nodes with replicated shard groups
- [ ] Hash and range sharding
- [ ] Online partition splitting
- [x] Shard-aware query routing (*by tenant*)
- [x] Automated failover and recovery tests
- [ ] Cross-shard query execution
- [ ] Workload-based rebalancing recommendations
- [x] Tenant isolation and resource quotas (*see [Tenants](aql.md#tenants); limits are on statements, time and space, not on memory*)
- [ ] Benchmarks against established database systems (*SQLite done, see Measurements; no server or vector database yet*)

## What is left

In the suggested order. The first group improves what exists. The phases after it add several
machines, and each depends on the one before.

### 1. Improve on one machine

| What | Now | Done when |
|---|---|---|
| Loading claims | 95,000/s, against SQLite's 120,000/s | Level with SQLite |
| Size on disk after `compact` | 3.4 MB, against SQLite's 2.3 MB. Much of the rest is what a claim keeps besides its text | A smaller file, or a decision that the difference is worth it |
| Comparison with other databases | Only SQLite | Published figures against PostgreSQL and a vector database, with a script to repeat them |
| Limits for agents and tenants | Statements, time and space | Memory is limited too, or a decision says why not |
| Looking inside a running server | `INSPECT` and `EXPLAIN` | Metrics for other tools to collect, and a list of slow queries |
| Other programs | AUREX's own clients, [`pipe`](connecting.md#any-other-language) for any language, MCP and the web page | Decided: whether to add the PostgreSQL protocol, a REST API, or neither |

### 2. Several machines (phases 5 and 6)

The model is Kafka's. A shard is a database with its own log and its own writer. One server leads
each shard, others follow it, and a small group of servers agrees on who leads. All of it is optional:
a database in a folder stays as it is.

| Step | What | State |
|---|---|---|
| Copies | [`follow`](connecting.md#keeping-a-copy-up-to-date) keeps a copy up to date, `INSPECT COPIES` shows how far behind it is, each connection checks that both are the same, and `promote` switches over | Done |
| Safe commits | [`-copies N`](connecting.md#losing-nothing): a change is answered as saved once N copies have it | Done |
| Readable copies | Queries on [a copy](connecting.md#keeping-a-copy-up-to-date) while it follows | Done |
| Failover | [Three or more servers](connecting.md#several-servers) agree with Raft on who leads, and take over from one that is lost. Tests cut the power and the network while clients write, and nothing answered as saved is lost | Done |
| Sharding by tenant | [Each tenant lives in one shard](connecting.md#tenants-on-several-servers), and clients are passed on to the server that leads it | Done |
| Moving shards | From one server to another while in use, resumable after a crash | Next |

Sharding is by tenant because staleness, `WHY`, merging, joins and transactions all follow links
between records and claims, and those stay within a tenant. So they work as they do now. **Cost:** one
tenant cannot outgrow one server. Not planned until that is a real limit: dividing one tenant by hash
or range, and transactions and queries across shards.

### 3. Advice on placing shards

- Which tenants to move, based on the workload

### 4. A database that tunes itself (phase 7)

- Notice slow queries, uneven shards and lack of space, and recommend what to do.
  [Advice on indexes](aql.md#indexes) is a first step.
- Apply approved changes within set limits, and undo them if they do not help. It never changes
  what a transaction guarantees by itself.

### Not planned

The PRD also asks for LSM trees, hash indexes and Bloom filters. They are
[not used](decisions.md#21-one-store-many-routes), as no measured query needs them. `compact`
works on a stopped database, not in the background.

## Measurements

One run on an Apple M1 with 8 GB of memory, 8 KiB pages, 10-byte keys and 100-byte
values, using `go test ./core/engine -run '^$' -bench . -benchtime 2s`. The data
fits in the cache. These are for spotting regressions, not for comparing products.

| Operation | Result |
|---|---|
| Read one record from 100,000, in its own transaction | 1.4 µs |
| Commit one durable update | 3.7 ms, mostly the disk sync |
| Load in key order, 1,000 records per transaction | 185,000 records/s |

Knowledge, on the same machine with 10,000 claims loaded
(`go test . -run '^$' -bench .`):

| Operation | Result |
|---|---|
| `REMEMBER`, committed durably | 4.0 ms, mostly the disk sync |
| `RECALL subject` (10 claims) | 0.05 ms |
| `RECALL * MATCHING` a word found in one claim | 0.013 ms |
| `RECALL * MATCHING` a word found in every claim, `LIMIT 10` | 8–9 ms |
| `RECALL * LIMIT 10` | 6 ms |
| `RECALL * WHERE confidence >= 0.8 LIMIT 10` | 4 ms |
| `RECALL *`, returning everything | 47 ms |

Durable `REMEMBER` statements from many sessions at once, which share commits:

| Sessions | Writes per second |
|---|---|
| 1 | 257 |
| 10 | 1,380 |
| 100 | 9,700 |

Records, with 20,000 orders and 2,000 customers (`go test . -run '^$' -bench Find`):

| Query | Without an index | With one |
|---|---|---|
| Find 10 orders by status | 0.59 ms | 0.009 ms |
| Find a customer's 10 orders by the customer's name | 2.6 ms | 0.012 ms |
| Find half of all orders | 4.5 ms | 4.2 ms |

The last query reads everything in both cases: the planner passes over an index that
leads to so much. Using the index would take 6.8 ms.

### Compared with SQLite

`go run ./bench` takes about a minute and needs `python3`, whose standard library
includes SQLite. Both sides hold the same data, take turns over three rounds, and must
find the same number of rows. Both sync every commit to the disk itself. Same machine,
SQLite 3.54.1, median times:

| Operation | AUREX | SQLite |
|---|---|---|
| Load orders, 1,000 per transaction | 120,000/s | 128,000/s |
| Load claims (SQLite: rows in a text index) | 95,000/s | 120,000/s |
| Find an order by primary key | 0.004 ms | 0.005 ms |
| Find 10 orders by an indexed field | 0.014 ms | 0.017 ms |
| Find 10 orders by the customer's name | 0.016 ms | 0.011 ms |
| Join 20,000 orders with customers, total by name | 6.9 ms | 7.9 ms |
| Search 20,000 orders without an index | 0.77 ms | 0.94 ms |
| Total of 20,000 orders | 1.17 ms | 0.99 ms |
| Count and total for each of 2,000 customers | 3.1 ms | 7.4 ms |
| Follow relations 3 deep | 0.011 ms | 0.043 ms |
| Text search, 1 match | 0.008 ms | 0.063 ms |
| Text search, best 10 of 100 matches | 0.14 ms | 0.19 ms |
| Insert or update one order, synced | 4.0 ms | 4.0 ms |
| 50 writers at once, each insert synced | 5,500/s | 191/s |
| Size on disk, in use, with logs | 12.6 MB | 6.6 MB |
| Size on disk, closed | 4.1 MB | 2.4 MB |
| Size on disk, after `compact` and `VACUUM` | 3.4 MB | 2.3 MB |

SQLite is faster at loading claims, on finding a few orders by the customer's name and on a
plain total, slightly faster at loading orders, and smaller on disk.

Read these with care:

- AUREX parses its statement every time; SQLite reuses prepared ones. SQLite's times
  include about 0.002 ms of Python per call. Without it, SQLite would be level on the
  primary key and ahead on the join.
- A claim is versioned, judged and indexed, so it costs more to store than a text row.
- The two rank text matches differently; only the number of rows is compared.
- AUREX shares one disk sync between waiting writers. SQLite's writers take turns, and
  here they are Python threads that wait and retry.
- Everything fits in memory, and there is one machine and one size of data.
