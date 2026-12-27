# Roadmap

Phases follow the original product plan, called the PRD here, but the agentic core was brought forward ahead of
SQL and the optimizer. [decisions.md](decisions.md) explains why.

| Phase | Scope | Status |
|---|---|---|
| 1 | Core storage engine | **Built** |
| 2 | Query engine | **Partly built**: AQL, typed records, references, secondary indexes, `EXPLAIN`, totals and grouping, parameters, changing fields. Not SQL or general joins |
| 3 | Cognitive database | **Mostly built**: claims, evidence, validity, provenance, recall by keyword and by meaning |
| 4 | Agent transactions | **Mostly built**: identities, branches, semantic merge, dependency tracking, checkpoint and resume, logins, limits on rate and time. Not limits on space |
| 5 | Distribution: membership, sharding, partitions, Raft, failover | Not started |
| 6 | Advanced distribution: online split and merge, distributed transactions | Not started |
| 7 | Autonomous intelligence | Not started |

Added beyond the PRD: automatic staleness, `WHY` and `IMPACT`, `AS OF` a decision,
the rule keeping guesses out of facts, learned trust, merge checks for changed
premises, sandboxed agents, fenced tasks, and a [macOS app](macos-app.md).

## PRD v1 acceptance criteria

- [x] Persistent CRUD with crash recovery
- [x] Native AQL parsing and execution (*see [aql.md](aql.md) for what is covered*)
- [ ] SQL compatibility for a documented subset
- [ ] B+ tree and LSM tree indexing (*B+ tree done*)
- [ ] MVCC and concurrent transaction correctness (*snapshot reads alongside one writer; no concurrent writers*)
- [x] Knowledge storage with evidence provenance
- [x] Semantic retrieval combined with structured filters
- [x] Agent branching and checkpoint recovery
- [ ] At least three nodes with replicated shard groups
- [ ] Hash and range sharding
- [ ] Online partition splitting
- [ ] Shard-aware query routing
- [ ] Automated failover and recovery tests
- [ ] Cross-shard query execution
- [ ] Workload-based rebalancing recommendations
- [ ] Tenant isolation and resource quotas (*logins, and limits on rate and time; not on space, and no tenants*)
- [ ] Benchmarks against established database systems (*SQLite done, see Measurements; no server or vector database yet*)

## Storage requirements without a phase

PRD section 5.3 requires these, but its roadmap does not schedule them: LSM trees,
hash indexes, Bloom filters, background compaction and MVCC. Encryption at rest is done.
Suggested: hash indexes in Phase 2, MVCC early in Phase 4, and LSM trees with
Bloom filters and compaction before Phase 5.

## Proposed next steps

1. Embeddings made for the caller by a local model, so that agents can search by
   meaning with plain text. (*Storing and searching supplied embeddings is done.*)
2. Less space on disk, and faster loading of claims. (*Records, claims and indexes have
   compact encodings, and lists of claims are packed into blocks.*)
3. A record of outside actions, so that a resumed task does not repeat them.
4. Records on branches.
5. The SQL subset and general joins.
6. Several machines: replication first, then sharding and failover.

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
| Load orders, 1,000 per transaction | 112,000–123,000/s | 116,000–124,000/s |
| Load claims (SQLite: rows in a text index) | 85,000–89,000/s | 116,000–122,000/s |
| Find an order by primary key | 0.003 ms | 0.005 ms |
| Find 10 orders by an indexed field | 0.010 ms | 0.017 ms |
| Find 10 orders by the customer's name | 0.012 ms | 0.011 ms |
| Search 20,000 orders without an index | 0.78 ms | 0.93 ms |
| Total of 20,000 orders | 1.07 ms | 0.99 ms |
| Count and total for each of 2,000 customers | 2.9 ms | 7.4 ms |
| Follow relations 3 deep | 0.020 ms | 0.043 ms |
| Text search, 1 match | 0.008 ms | 0.062 ms |
| Text search, best 10 of 100 matches | 0.14 ms | 0.19 ms |
| Insert or update one order, synced | 4.0 ms | 4.0 ms |
| 50 writers at once, each insert synced | 5,200–5,800/s | 190/s |
| Size on disk, in use, with logs | 16.9 MB | 6.6 MB |
| Size on disk, closed | 7.6 MB | 2.4 MB |

SQLite is faster at loading claims, about level on loading orders, on the join and on a
plain total, and about three times smaller on disk.

Read these with care:

- AUREX parses its statement every time; SQLite reuses prepared ones. SQLite's times
  include about 0.002 ms of Python per call. Without it, SQLite would be level on the
  primary key and ahead on the join.
- A claim is versioned, judged and indexed, so it costs more to store than a text row.
- The two rank text matches differently; only the number of rows is compared.
- AUREX shares one disk sync between waiting writers. SQLite's writers take turns, and
  here they are Python threads that wait and retry.
- Everything fits in memory, and there is one machine and one size of data.
