# Architecture

This describes the code as it is. See the [roadmap](roadmap.md) for what is planned.

| Package | Responsibility |
|---|---|
| `cmd/aurex-cli` | AQL shell; starts the MCP server and the local server, and connects programs in any language with `pipe` |
| `server/local` | Shares one open database with other processes over a socket or the network, and keeps a cluster of servers together |
| `server/web` | The page for a browser on the same computer, and the HTTP requests behind it |
| `clients` | Python and Node clients for the local server |
| `server/mcp` | Model Context Protocol over standard input and output |
| `aurex` (root) | Sessions: running statements, transactions, sandbox rules |
| `query/aql` | Lexer, parser, values and conditions |
| `cognitive` | Claims, state, confidence, recall, branches and merging |
| `agent` | Agent registry and tasks |
| `record` | Typed collections |
| `internal/kv` | Values under composite keys, as JSON or in a binary form, and the change counter |
| `core/engine` | Public API, transactions, catalog, checkpoints, recovery |
| `core/router` | Chooses how a query reaches its data; holds the graph and embeddings in memory |
| `core/index/graph` | In-memory graph search, used by the router |
| `core/index/btree` | B+ tree holding records, cursors, large values |
| `core/buffer` | LRU cache of committed pages |
| `core/wal` | Write-ahead log |
| `core/storage` | Page reads and writes in the data file |
| `core/page` | Page layout and checksums |
| `core/vfs` | Filesystem interface, plus the crash-simulating version used by tests |

## In pictures

These are simplified. The sections below have the details.

### A write survives a power cut

AUREX answers only once a change is in the log on disk. After a crash, it replays the log.

![A change goes to a private copy of a page in memory, then to a log that is synced to disk, and only then does AUREX answer. After a power cut the log is replayed, so everything answered as saved is still there](images/write.gif)

### A conclusion becomes stale

Each claim remembers the revision of what it was based on. A mismatch means it is stale, so nothing
has to be updated and nothing can be missed.

![Each claim remembers which revision of its premise it used. When the premise gets a new revision, the claim that used the old one is stale, and so is the decision based on it](images/stale.gif)

### A query finds its record

A key or an index leads straight to the right page. Without one, AUREX reads the whole collection,
and `EXPLAIN` suggests an index.

![A search by id reads three pages of a tree: the top, one in the middle and one at the bottom. A search without a key or an index reads every page at the bottom](images/find.gif)

### Writers share a disk sync

Changes that arrive while the disk is busy are saved together. That is why many writers at once are
much faster than one.

![While one change is being synced to disk, other writers wait together, and then all go to disk in the next sync](images/sync.gif)

## How knowledge is stored

Each change to a claim appends a version keyed by claim, branch and sequence
number. One counter orders every change in the database. A branch records its
parent and the counter value when it forked, so reading a claim on a branch means
taking the branch's own latest version or, failing that, the parent's latest from
before the fork. `AS OF` uses the same rule with an earlier limit.

Each version also has a revision number that changes only with its content. A
conclusion records the revision of each premise it used. It is stale when a
premise's current revision differs, or the premise cannot itself be relied on.
Confirming and merging keep the revision, so they disturb nothing.

System data lives in `sys/` collections and records in `rec/` collections of the
storage engine, so one transaction can cover knowledge, tasks and records.

### Routes

The storage engine holds the only copy of the data that counts. `core/router` keeps
the graph and the embeddings in memory as well, and checks them against the
transaction that is reading: the graph by a version number that changes in the same
transaction as the graph, with notes of what each commit changed, and embeddings by reading the entries added since. A copy
that does not match is updated or bypassed. After a restart they load on first use; a server loads the embeddings when it starts.

`core/index/hash` and `core/page/epax` are separate experiments that the database does
not use. [decisions.md](decisions.md) section 21 explains why.

The rest of this page describes the storage engine.

## How a write happens

1. The transaction takes the writer lock, so only one runs at a time.
2. The first change to a page makes a private copy. All edits go to private
   copies, including edits to the free list and catalog. If there are many, those not
   used lately wait in a temporary file.
3. Commit appends the changed pages, or just the bytes that changed, to the log,
   followed by a commit record, and syncs the log. **The transaction is now durable.**
4. Commit adds the new pages to the cache without waiting for readers. Pages that
   active readers still need are kept until those readers finish. If the transaction was
   too large for memory and nobody is reading, new readers wait for this step instead.
5. Changed pages reach the data file later, by cache eviction or a checkpoint.

Rollback discards the private copies. Uncommitted data never reaches the data file, and
in the log it lacks the commit record without which it does not count,
so recovery has nothing to undo.

A checkpoint writes all changed pages to the data file, syncs it, then starts a
new log segment and deletes the old one. It runs when the log passes 64 MiB
(configurable), on `Checkpoint`, and on `Close`.

## Recovery

`Open` replays every committed transaction in the log, writes the resulting pages
to the data file, syncs, and starts a new log. The first record for a page in each
segment is a full image, so replay never depends on what the data file contains,
and a half-written page does no harm. Recovery can itself be interrupted at any
point and repeated.

If the log ends in a damaged record, that is normally a commit interrupted by the
crash, which was never acknowledged, and it is dropped. If records of a *later*
transaction follow the damage, acknowledged data has been lost, and `Open` returns
`ErrCorrupt` rather than quietly discarding it.

## Guarantees

- **Atomicity:** after a crash, each transaction is present in full or not at all.
- **Durability:** when `Commit` returns nil, the change survives process and power
  failure, provided the disk honours sync requests. On macOS, Go's `Sync` uses
  `F_FULLFSYNC`, which asks the drive itself to flush.
- **Isolation:** serializable. Writers run one at a time, and a reader sees one
  committed state throughout.
- **Corruption:** damaged pages and log records are reported as `ErrCorrupt`. They
  are not repaired; that needs a backup or a [copy that follows](#copies). Damaged pages of such a
  copy are replaced when it next connects.

If a write or sync fails, the database stops accepting work and returns
`ErrFailed`. After a failed sync the operating system may have discarded the data,
so retrying could report success falsely. Reopening recovers. A commit that itself
returned `ErrFailed` may turn out to have been saved or not.

## Copies

`follow` keeps a copy of a database up to date, over the socket or the network
(`core/engine/feed.go`).

1. The copy sends a hash of each page it has. The database sends the pages that differ, as one
   read transaction sees them.
2. Each commit then notes which pages it changed. The next batch is those pages, again as one read
   transaction sees them. So a batch can cover many commits, but never part of one.
3. The copy writes a batch to its own log and syncs it before confirming. Only then does the next one
   start, so a slow copy gets fewer and larger batches, and commits never wait for it.

With `serve -copies N`, a commit returns once N copies have confirmed a batch that includes it. It
waits after giving up the turn to write, so commits made meanwhile share a batch. If fewer than N are
connected, it fails before anything is written. If they do not confirm within 10 seconds it returns an
error of its own, as the change is saved here and stays.

A power cut on either side leaves the copy as the database was at some moment. The file `COPY` in
its folder keeps others from opening it, until `promote` removes that. `follow` itself opens it, and
serves it to readers: a batch becomes visible as a commit does, and those already reading keep the
state they began with. While a batch is being sent, the
old versions of pages that change meanwhile stay in memory, as for any long read.

### Clusters

A cluster is a few servers with a copy each. It is Raft, with the database in place of Raft's log
([why](decisions.md#46-raft-with-the-database-as-its-log)). `server/local/node.go` has all of it:

1. Every commit carries a position: the term of its leader, and a number that counts commits. It is
   in the first page, so a copy has it too.
2. The leader sends its changes as to any copy, and answers once more than half of the servers have
   them.
3. A server that hears nothing for 1.5 to 3 seconds asks the others for their votes. They give one in
   each term, saved to disk first, and only to a server whose position is not behind their own. So
   whoever wins has everything that was answered.
4. The new leader begins with a commit of its own, and lets clients in once more than half have that.
5. A copy that voted in a later term confirms nothing more to an earlier leader, so that one can
   save nothing. It steps down when it hears of the later term, or after 5 seconds without the others.

The file `CLUSTER` in the folder has the servers, their secret, and the term and vote. A server with an
empty folder has no vote, as it may have lost what it confirmed.

## Shards

A tenant's record can name a shard, which is another database. Its id is random, so that it is
the same tenant wherever it is, and its tokens begin with that id. All of it is in `shard.go`
and `server/local/shard.go`:

1. A client says hello to the first server with a token, or as the owner with a tenant's name. The
   server finds the tenant in its list.
2. If a shard has it, the server says the same hello there, or logs in with the token for hosting if it is
   the owner. From then on it passes on what either side sends, unread.
3. `CREATE TENANT ... ON` makes the tenant on the shard first and then puts it on the list. `DROP TENANT`
   also begins with the shard. Both can be repeated. No transaction is open while waiting for the shard.

The shard keeps for each such tenant which database it belongs to. The token for hosting reaches only
those, and is checked again for each statement.

## Limits

| | |
|---|---|
| Page size | 4 to 32 KiB, a power of two; 8 KiB by default; fixed at creation |
| Key | 1 byte to one eighth of a page (1,024 bytes by default) |
| Value | 64 MiB |
| Transaction | 16,384 changed pages in memory, configurable; the rest wait on disk, which needs room for them |
| Recovery | Reads the log twice; keeps in memory only where each page is |
| Processes | One opens the database, enforced by a lock file; others connect through a server, which `aurex-cli serve` runs, and `start` and `pipe` run in the background |

Other known limitations:

- A long-running reader does not delay commits, but the old pages it may need stay
  in memory until it finishes.
- The data file never shrinks. Freed pages are reused.
- Encryption hides data but does not detect deliberate changes. File sizes are visible.
- Copying the directory is safe only while the database is closed. Otherwise use
  `BACKUP TO`, which copies one moment while others read and write.

## How it is tested

- **Crashes:** a simulated disk cuts power at every disk operation of a workload,
  keeping a random subset of unsynced sectors and file renames, and often crashes
  again during recovery. After each crash the database must hold exactly the
  acknowledged data (the commit in flight may be present or absent, but whole),
  pass a full structural check, and accept new writes.
- **Model comparison:** random operations are compared with an in-memory map at
  three page sizes, with a tiny cache to force eviction.
- **Structure:** `Check` verifies key order, key ranges and tree depth, and that
  each page is used exactly once or free, so leaks and double use are both caught.
- **Clusters:** three and five servers in one process, with power cuts and a network that loses
  everything on the way, while clients write. Nothing that was answered as saved may be missing on any
  server, nor anything that was refused be there, no two may lead in one term, and all must end up the
  same.
- **Copies:** connections cut at random while others write, and power cut at every disk operation of
  the copy. What is on its disk must each time be one state that the database had. It must also
  become the same again after damage, `compact`, and a restored backup.
- **Failures:** failed syncs, damaged files and a missing data file.
- **Concurrency:** readers running against a writer, under the race detector.

- **Knowledge:** staleness, trust, disputes and time travel; each kind of merge
  conflict under each preference; and random merges compared with a simple model.
- **Tasks:** power cuts throughout a run that saves findings and checkpoints
  together, checking that they never separate.
- **Language:** malformed input, and random input from Go's fuzzer.

The simulated disk treats directory creation as always durable, so that one step is
not covered. Real power loss on physical hardware has not been tested.
