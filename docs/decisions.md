# Design decisions

Each entry gives the choice, the reason and the cost. Decisions marked *revisit*
are expected to change in a later phase.

## 1. Redo-only log; uncommitted pages stay out of the data file

The alternative, ARIES-style undo and redo, allows transactions larger than memory
and concurrent writers, but is much harder to get right. With redo only, rollback
is free and recovery is one forward pass, small enough to test at every crash point.

Changed pages used to have to fit in memory. Now a transaction keeps 16,384 of them there,
128 MB by default, and sets the rest aside in a temporary file. That needs no undo: the
file belongs to one transaction, is never synced, and is deleted when it ends or when the
database is next opened. Committing and recovery go through the pages one at a time.

**Cost:** a large transaction writes its pages up to three times, to that file, the log and
the data file. Updating 500,000 records at once took 300 MB instead of 750 MB. It was about as
quick as before in key order, but took nearly three times as long in scattered order, so
splitting such a load is better. While it commits, new readers
wait. If others are already reading, the old and new pages stay in memory instead.

## 2. One writer at a time *(revisit in Phase 4)*

This gives serializable isolation without lock management or deadlocks.

**Cost:** writes do not scale across cores, and each commit pays for its own disk
sync. The original product plan (the "PRD" on this page) requires MVCC with concurrent writers. That will add version
information to records, and so change the record format.

## 3. Cached pages are immutable

A commit replaces pages instead of editing them, so readers need no latches or
pins, and Go's garbage collector frees a page when its last reader finishes. It
also prepares for snapshot reads that do not delay commits.

**Cost:** each changed page is copied once per transaction, which creates garbage.

## 4. Records live in the B+ tree

There is no separate heap file. A lookup by key is one tree descent, and scans by
key are sequential.

**Cost:** secondary indexes will have to refer to records by key, adding a second
descent.

## 5. Full page image after each checkpoint

This protects against torn pages without a double-write area, and makes replay
independent of the data file.

**Cost:** more log volume just after a checkpoint.

## 6. Stop on I/O failure

See "Guarantees" in [ARCHITECTURE.md](ARCHITECTURE.md). Availability is given up to
avoid reporting a commit as durable when it may not be.

## 7. Pure Go, no C yet

The PRD allows C for selected low-level components. No measurement yet shows a need,
and cgo would complicate builds, debugging and race detection.

## 8. Agentic features before SQL

The PRD builds a full query engine first. The agentic core was brought forward
because it is what sets AUREX apart, and it needed only storage.

**Cost:** existing SQL applications cannot use AUREX yet.

## 9. Claims are structured, not free text

A subject, attribute and value let the database find contradictions and changed
premises by rule, with the same answer every time and no model involved.

**Cost:** writers must choose consistent names, and `acme.ceo` will not match
`acme.chief_executive`.

## 10. Reliability is computed on reading

Storing a "stale" flag would mean updating every dependent on each change, on
every branch, and could go wrong. Computing it is always right, including in the
past.

**Cost:** reads follow the chain of premises.

## 11. Merges stop by default

Combining conflicting knowledge silently is worse than asking. The caller must
choose a side.

## 12. Tasks use epochs, not timed leases

A lease has to guess how long to wait before declaring a worker dead. Here a new
`RESUME` always wins at once, and the old worker's next write is refused.

**Cost:** two live workers for the same agent can take a task from each other.

See also [38](#38-the-task-queue-is-read-not-run), which adds leases for tasks that anyone may take.

## 13. Claims and records are stored in a compact binary form

Both were JSON at first. Parsing it took half the time of a search, and most of what
was parsed was then thrown away.

- A **record** is a bit for each field, then the values in the order of the schema.
  Conditions are tested on the stored bytes, in the page itself, so a search without
  an index builds a row only for the records it returns.
- A **claim version** is its fields in a fixed order, leaving out what is usual, such
  as being on `main` or having the writing agent as its source.
- Records and claims stored as JSON, or in an earlier binary form, are still read, and take the new form when next
  written. So an old database opens as it is, and gets faster as it is used.
- A claim remembers the content of a record by a hash of its JSON. That is still how
  the hash is made. Otherwise every claim that rests on a record would have become
  stale.

Small things that are read once per task or agent, and schemas, are still JSON.

**Cost:** stored values can no longer be read by eye, and an earlier version of AUREX
cannot open a database that this one has written to.

## 14. Concurrent statements share a commit

Most of the cost of a write is the disk sync, so statements that arrive while one
is running are committed together (`group.go`). None is acknowledged before it is
durable, and one that fails is taken out and does not affect the others.

`engine.DB.Batch` does something similar but is not used here: its leader keeps
working until no calls are waiting, so under steady load it may not return. In a
3-second test with 16 callers, one call took 2.3 seconds.

**Cost:** a statement may run more than once before it is saved. Statements inside
`BEGIN` are not grouped, because the session holds the writer until `COMMIT`.

## 15. The word index covers all versions and branches

It lists every claim that has ever contained a word, and readers then check the
version they can see. One index therefore serves every branch and past time.
Databases made before it existed are indexed when opened.

**Cost:** every distinct word in a claim adds to the index, and nothing is ever
removed from it. Section 23 explains how it is kept small.

## 16. Processes share a database through a local socket

A socket file is protected by file permissions, so sharing a database needs no
passwords, certificates or open port. The process that serves is the only one that
touches the data files, which keeps the storage engine simple.

**Cost:** it works on one computer only. Access over a network needs authenticated
agents and encryption first.

## 17. Joins follow references

`customer.name` says what is wanted without repeating how the collections relate,
which is easier for people and language models to get right than join conditions.

**Cost:** queries that need every customer, including those without orders, or that
join on something other than a reference are not possible yet.

## 18. Indexes cannot change results

Records are always visited in primary key order, and conditions are always checked
on the record itself. Tests compare databases with and without indexes.

**Cost:** an index does not yet save sorting for `ORDER BY`.

## 19. Claims pin the content of records

A claim stores a digest of each record it rests on, so changing the record makes the
claim stale without any trigger, and a change that is undone restores it.

**Cost:** any change to the record counts, even to a field that did not matter.

## 20. Claim headers instead of a column page format

Each version of a claim has a binary header of about 50 bytes, stored apart from its
text in `sys/heads`: validity, kind, source, confidence as given, whether it has
evidence, and its size in tokens. `RECALL` rules claims out and ranks them by header,
then reads the best first and stops once no unread claim could change the answer.

This takes the useful idea of Epistemic PAX (`core/page/epax`, a separate experiment
that nothing uses) without a new page type, so crash recovery, snapshots and branches
work unchanged. Two things differ on purpose:

- State and final confidence are not stored, as they depend on the time, the branch,
  the premises and the source's record. The header gives an upper limit instead.
- Headers are never changed in place. `CONFIRM` adds a version, which is what makes
  `AS OF` and branches possible.

Tests compare answers with reading every claim, on random branches and past times.

**Cost:** one more small write per version. Every header is still checked when no
subject or word narrows the search.

## 21. One store, many routes

An earlier router gave each engine its own copy of the data: small writes went to
the B+ tree and large batches to an LSM tree, with embeddings, the graph and claim
summaries in memory only. An update that went to the other engine was lost after a
restart, and a scan mixed old and new values.

Now all writes go to the transactional store, and the router only chooses how to
read. What it holds in memory can be thrown away at any time.

- **Traces** use the graph in memory if it is current. If not, an outgoing trace
  follows stored relations, and loads the graph only after reading 1,000 of them.
  That bounds the cost of a wrong choice without needing statistics.
- **Embeddings** are compared one by one, unless the query says `APPROXIMATE`. Then they are
  sorted into groups around centres worked out from a sample, and only the groups nearest the
  search are compared: 5,000 embeddings or a tenth of them, whichever is more, and further
  groups while too few claims qualify. Embeddings that are in no group yet, and those the
  transaction itself wrote, are always compared. An experimental HNSW index was quicker, but
  took 25 s to build for 20,000 and found only 45% of the true ten nearest. The groups are made in
  the background, and searches compare every embedding until then: that takes a small part of the
  time. They are not saved, so that no write has to keep a second copy right. Sorting the centres
  into sets too made them up to three times as fast to make, but found 76% of the ten nearest
  instead of 85% in a hard case, so every centre is compared.
- **LSM, hash and Epistemic PAX** are not used. Each would need a second home for the
  data, and no measured query needs them.

An approximate search is asked for in the query, not set for the database, because it changes
what an answer means. For 37,000 sentences from the comments in Go's source, embedded by
all-minilm (384 numbers), on an M1 that was busy with other work:

| `RECALL * NEAR ... LIMIT 10` | Exact | Approximate |
|---|---|---|
| Median time | 60 ms | 6 ms |
| Of the true ten, found | 100% | 95% |

Most of the exact search's time goes on the headers of all claims, which the approximate one
need not read. Making the groups took about 1 s, during the first such search.

Tests compare every route with a plain read of the store: inside transactions, after
rollbacks, from old snapshots and after restarts.

Each commit notes which relations it changed, and the graph in memory is brought up to date
from those notes when next it is needed. With 100,000 relations, a change and then a `PATH`
took 133 ms when that meant loading the graph again, and now takes 1.2 ms. The notes are not
stored. If they have a gap, or cover more than a quarter of the graph, it is loaded again.

**Cost:** a transaction that has changed relations itself does not use the graph in memory,
so its `PATH` or incoming `TRACE` loads the graph for that statement alone. Embeddings take 4 bytes per number in
memory, up to 256 MB; beyond that they are read from disk for each search.

## 22. Index entries wait and are written in order

A claim adds to about a dozen places in indexes, in no useful order. Finding the page for
each one cost more than writing it. So index entries are collected in memory, and are
sorted and written page by page when the transaction commits or first reads that
index. This takes the useful part of an LSM tree, its write buffer, without its cost:
there is still one place to read.

Tests mix delayed writes with all others, and cut the power at every disk operation.

**Cost:** memory for the entries, up to 65,536 of them for each index.

## 23. Lists of claims are packed into blocks

The word index had an entry for each word of each claim. In a test with 10,000 claims
that was 80,000 of 130,000 entries, and 78% of the bytes in their keys repeated the
key before. Now each word has a list of claim numbers, as text search engines do
(`core/engine/numbers.go`). A list is stored in blocks of about 256 bytes, holding the
distance from each number to the next, mostly one byte each. A transaction gathers what
it adds and changes each list once: a word in 1,000 new claims costs a few writes, not
1,000. The claims of each branch are listed in the same way.

Blocks of a list never overlap, and every number belongs to exactly one, so adding a
number twice changes nothing. Entries written singly by an earlier version stay where
they are, and are read along with the blocks.

Pages also fill better. Keys often arrive in order in the middle of a tree, such as
claims k2000 to k2999, and splitting a page in half there left every page half empty.
A page now remembers where the latest entry went, and splits next to it if entries
are arriving in order.

Together with shorter keys, this took 10,000 claims from 9.0 MB to 3.2 MB.

**Cost:** adding one claim rewrites the last block of each of its words, up to about
256 bytes, instead of adding an entry of about 20.

## 24. The planner compares an index with reading everything

Reaching a record through an index costs about five times as much as passing over it in
a full read, so an index that leads to a fifth of a collection saves nothing. Up to 1,000
entries are counted. After that, their number is estimated by reading the pages at both
ends of the range and a few between, and taking the rest to be as full. This needs no
stored statistics, and was within a quarter of the truth or better in tests.

A `LIMIT` without `ORDER BY` counts in favour of a full read, which can stop early.

**Cost:** the factor of five was measured with small records in memory. It will be wrong
for large records, or a collection much larger than the cache. The `LIMIT` rule supposes
that matching records are spread evenly.

## 25. Parameters replace tokens, not text

Values are put in after the statement is split into tokens, each as a single token that
is not a keyword. There is therefore nothing to escape, and one rule covers every place
where a literal is allowed.

**Cost:** the statement is still parsed each time, since values are part of what is
parsed. Parsing took 0.4 µs for a typical claim.

## 26. Network clients pin a certificate and log in with a token

The server makes its own certificate, and the address given to a client holds its
fingerprint. This needs no domain, certificate authority or renewal, and there is no way to
connect without encryption by mistake. The certificate is stored in the database, so a
restored backup is recognised. Tokens are random, so a plain hash of them is safe to store.

The address reads like a user name and password, but the password is always a token that AUREX
made. One that a person chose could be guessed over the network, and would need a slow hash and a
limit on attempts. The token alone says who it is for; the name is there for people, and is checked.

Only the socket can manage tokens and limits. A stolen token therefore cannot make others.

**Cost:** clients must check the fingerprint themselves, and ordinary certificates cannot
be used. A token is looked up again for each request, so that revoking works at once.

## 27. Encryption below the storage engine

Files are encrypted under `core/vfs`, so pages, the log and recovery are unchanged. XTS
keeps lengths the same. Appending to the log rewrites up to 15 durable bytes with the same
ciphertext, and so is as safe against power cuts as before; the crash tests run with
encryption too. Authenticated modes would detect tampering, but need space for a tag in
each page and a rewrite of the log's last block, which a power cut could then destroy.

**Cost:** tampering is not detected, and someone who sees the disk repeatedly can tell
which 16-byte blocks changed. Encrypting took 9 µs for a page of 8 KiB.

## 28. Changing fields rewrites records

`ALTER COLLECTION` writes records again at once, instead of keeping several versions of the
schema. Reading stays simple and fast.

**Cost:** it takes time in proportion to the collection, blocks other writers meanwhile, and
must fit in memory.

## 29. Joins choose their own order, and results keep theirs

A join looks each record up, or reads a collection once into memory, whichever is thought
cheaper from the sizes of the collections and what their conditions leave. Collections are
taken in any order for plain joins, and after those for `LEFT` ones. Results still come in
the order of the primary keys as written, because results must never depend on the plan.

**Cost:** when the best order is not the one written, the results are sorted, and what is
matched in memory must fit there. How common a value is in a field without an index is a
guess, so some plans are not the best.

SQL is read into the same statements as AQL instead of having its own engine, so there is
one meaning to test. Random queries are compared with SQLite, including their order.

**Cost:** only what AQL can express is there, and quotes follow AQL: double quotes can hold
text.

## 30. Branches of records are layers of what differs

A branch stores only the records and index entries that differ from its parent as it is now.
Before the parent changes one, it leaves the old version with each open branch. So making a
branch costs nothing however large the database, the branch keeps a steady view, and the
same code reads records and uses indexes on every branch.

**Cost:** while branches are open, changing a record for the first time since each forked
writes it once more for each. Records on a branch are read a little slower. Definitions of
collections are not branched.

## 31. Index entries hold their key once

An index entry is the indexed fields followed by the primary key, and used to hold the primary
key again as its value. Now it is read from the end of the entry. Integers in keys take as many
bytes as they need, in collections made from now on. Pages were left as they are: sharing the
beginnings of keys within a page would save more, but slow down every read.

**Cost:** the data format is now version 2. A database opened by this version cannot be opened
by an earlier one. Collections made before keep their longer keys until they are made again.

## 32. The model is asked outside of transactions

A claim is saved at once and listed as waiting for its embedding, in the same transaction. A
background worker asks the model and saves what it makes. So writing is as fast as without a
model, and works when there is none.

**Cost:** for a moment a claim can be found by its words but not by its meaning. A search by
meaning therefore gives waiting claims a few seconds first.

## 33. Concurrent transactions are run twice

`BEGIN CONCURRENT` tries its statements on a private copy, and `COMMIT` runs them again on the
database as it is, saving only if every result is the same. That is correct whatever the
statements are, needs no locks and no list of what each one read, and leaves the storage engine
with one writer, whose crash safety is well tested.

**Cost:** the work is done twice, and a transaction can be refused though its changes would
have been the same. A total over a busy collection conflicts with every change to it. `BEGIN`
still makes others wait, as before, and never has to be repeated.

## 34. Relations are stored in binary, and origins are derived

A relation's ends and name are its key, so its value no longer repeats them, and holds nothing
when the weight is 1 and there are no properties. The list of where each claim was first made
is gone, as the claim's first version shows it. `compact` rewrites relations from earlier
versions, and shortens the keys of collections made before 0.3.0.

**Cost:** the data format is now version 3. A database opened by this version cannot be opened
by an earlier one.

## 35. A query within a query runs once, first

A subquery that does not depend on the query around it is answered before the outer one and
replaced by its values, which can then use an index as any constant does. Others are run by the
general executor; see [39](#39-two-ways-to-run-a-query).

## 36. A tenant is a space in the same engine

Each tenant is a set of collections under its own prefix, which the engine adds to every name.
Code above the engine cannot leave it out, so a query needs no check that could be forgotten.
One file, log and backup serve all tenants, and a thousand small ones cost little. Each has an
id that is never used again, so an old session or token cannot reach a later tenant with the
same name.

**Cost:** tenants take turns to write, share memory, and are encrypted with one key. Creating
or dropping any collection reads the list of all of them, which takes some milliseconds with a
thousand tenants.

## 37. Permissions are checked where data is opened

An agent may do everything until it is restricted, so nothing changes for existing databases.
For a restricted one, statements that are not listed are refused, so a new kind of statement
starts out forbidden. Reading is checked where a query opens a collection, since joins,
references and subqueries all lead there.

**Cost:** permissions are for whole collections, not for single records or fields.

## 38. The task queue is read, not run

Tasks that wait are kept in the order in which they should be done, so `NEXT TASK` reads the
first that is ready, in the same transaction that takes it. The database has no scheduler: a
lease that has run out, a pause before trying again and a time to start are all judged when
somebody asks. So nothing happens at a time that no transaction shows, and a crash can miss
nothing. A lease is optional, and an old worker is still shut out by its epoch, not by a clock.

**Cost:** workers have to ask again and again. A task that repeats is made when the one before it
ends, so one that nobody takes does not pile up, but its missed times are lost.

## 39. Two ways to run a query

`FIND` and the SQL that means the same go to a planner that streams records and chooses among
indexes and join orders. All other SQL goes to a second, general executor, which works on rows in
memory and gets its records from the first, passing down the conditions that it can. A
statement is parsed for the first if possible, so what was fast stays as it was.

The general one is compared with SQLite: 61 queries on random data must give the same rows.

**Cost:** two pieces of code know how to join, and big general queries need memory, limited to
5,000,000 rows for each step.

## 40. Advice on indexes, not automatic ones

The database counts reads that an index would have shortened, and `INSPECT ADVICE` ranks them. It
does not make the index, since each one slows down writing and takes space, and only the owner
knows whether a slow query matters.

**Cost:** the counts are kept in memory, and start again when the database is opened.

## 41. Triggers are SQL, and split in two

The body is a list of statements, as in SQLite, so there is no second language to run. `BEFORE`
may only change or refuse the record at hand, and `AFTER` waits until the statement is done, so
no trigger sees a statement half finished and no write happens under one that is still reading.
Merging runs no triggers, since their effects are already on the branch.

**Cost:** each run looks up its names again, so a trigger on a large load is slower than the same
statement written once by hand.

## 42. Claims are kept in the order of their numbers

Claims used to be sorted by id as text: `k1`, `k10`, `k100`, `k2`. So each batch of new claims
went into the middle of older ones, and left pages about 70% full. Now the keys hold the number,
in two to four bytes for most databases, and new claims go at the end, which fills each page.
10,000 short claims take 30% fewer pages. Loading them is only slightly faster, as most of that
time goes to other work and to waiting for the disk.

A database of an earlier version is converted when it is first opened, in one transaction, so an
interruption leaves it as it was. The alternative, reading both kinds of key for ever, would put
two orders in every search.

**Cost:** the data format is now version 5. A database opened by this version cannot be opened by
an earlier one. The first opening takes longer. The file does not shrink by itself; `compact`
does that. Claims that rank equally are now listed by number, so `k9` comes before `k10`.

## 43. The web page works only on the same computer

The page is part of the program, so the Docker image needs nothing else. It uses plain HTTP: a
browser would warn about a certificate that the server made itself, and people would learn to click
the warning away. So the server answers only requests addressed to `localhost` or a loopback
address. This also stops another website from reaching it by pointing its own name at this computer.

A login gives the browser a random key, which the page sends in a header. A cookie would be sent to
every other server on `localhost`, whatever its port, and by requests that other websites start.

Each open page has its own session, so two of them can be on different branches. Every request
says which branch it expects and whether a transaction is open. If the session is gone, as after a
long pause, a new one goes to that branch first, and nothing is run if a transaction was lost. So a
change meant for a branch or a transaction cannot end up in main.

**Cost:** using it from another computer takes a tunnel. A login does not survive a restart.

## 44. Any language connects through a program, not a library

SQLite is a library that nearly every language can load. AUREX is written in Go, and a Go library
brings its whole runtime into the program that loads it. That breaks programs which fork, as
Python's often do, and a fault in either would stop both. Only one process could have the database
open, too.

So `aurex-cli pipe` carries requests and replies, as lines of JSON, over standard input and output,
which every language that can start a program has. If there is no server it starts one in the
background, as the Python and Node clients do. The lock on the database decides who serves it when
several start at once, and the rest connect to that one. A server started like this stops after a
minute without clients. One that connects at that moment is turned away before it has run anything,
and starts another.

**Cost:** `aurex-cli` must be installed. Each session has a small process of its own, and each
request crosses to the server and back. A Go program cannot open the database itself until the
server has stopped.

## 45. A copy receives pages, not statements or the log

A copy could repeat the statements, but those that ask for the time, a random token or a model would
give something else. It could receive the log, but the log is deleted at each checkpoint. Keeping it
for a copy that is away could fill the disk, and a copy that is too far behind would need another way
to catch up anyway.

So the database sends the pages that changed, as one read transaction sees them, and remembers only
their numbers, and only while a copy is connected. When it connects, both sides compare hashes of all
pages. This one step makes the first copy, catches up after an interruption, and puts right whatever
else happened, such as a restored backup, `compact` or a damaged page. Nothing about copies is stored
in the database.

A copy is behind by a moment, since commits do not wait for it unless asked to. Waiting makes each
commit as slow as the network, and stops all writing when the copies are away, so it is a choice, as
in Kafka: `-copies N` is its `acks=all` with `min.insync.replicas`. Like there, a change that was saved
here but not confirmed in time is not undone, as a copy may have it already. Switching over is done by a person:
with two computers, neither can tell whether the other has failed or only the network between them.

The token for it is of a kind of its own. A copy has every tenant, the hashes of all tokens and the
server's private key, so no agent's token should be enough.

**Cost:** connecting reads both files in full. A small change sends whole pages, compressed. The last
changes before a failure can be lost.

A copy can be read, as a batch is shown to readers like a commit. What is kept in memory between
statements holds the version of the data that it came from, so it notices. That fails if the copy jumps
to another history, as when a backup was restored. So the first batch on each connection, if it
changes anything, waits until no statement is running and clears that memory. A copy refuses `BEGIN`,
even for reading, as an open transaction would hold that up.

## 46. Raft with the database as its log

Raft usually keeps a log of its own, and applies it to the database. That would write everything twice
more, and need snapshots for servers that are far behind. Copies already solve that part, so only
what Raft says about its log is kept, for the database as a whole: a position made of a term and a
number, which is compared when voting. Where Raft removes entries that the leader does not have, the
copy compares pages and takes the leader's.

- **The first server leads alone until enough others have the database.** Otherwise two empty servers could
  outvote the only one with data. It gives the database to no more than it needs until then.
- **A server asks "would you vote" first**, and the others refuse while they hear from a leader. So one with a
  bad connection does not interrupt the rest.
- **Changing role closes the database and opens it again.** That takes a moment, but there is one way
  in which a copy or a database begins, and it is tested by itself.
- **Reads ask nobody.** A leader that has been cut off can answer with old data until it steps down.
  Asking the others for each read would cost a round trip each time.

**Cost:** the servers cannot be changed while in use. A copy whose history differs reads both files in
full.

## 47. A tenant is what moves, and a server passes clients on

Data has to be divided somewhere. Staleness, `WHY`, merging, joins and transactions all follow links, and none leave a
tenant. Divided by tenant, they work as they did, and no transaction needs two servers.

- **The list of tenants is in one database**, not in a service of its own. Tokens contain the
  shard's address, so the list is needed to manage tenants, and not for each connection. It can be a
  cluster like any database.
- **The server passes connections on**, instead of telling clients where to go. So every client works,
  in any language and of any version. **Cost:** a client that uses the first server's address takes a detour. The
  token's own address does not.
- **Tenants have random ids**, 80 bits long. A counter would give two databases the same ones.
- **One database's tenants on a shard are out of reach for the shard's own tenants, and the other way
  round.** But databases that share a shard trust each other, as a token for hosting reaches the
  tenants of all of them.

**Cost:** one tenant cannot be larger than one server, and there is no query across tenants.

## 48. Repository layout

This follows the PRD, with these differences: transactions and recovery are part of
`core/engine`, as they share its private state; `core/vfs` is added for crash
testing; `cognitive` and `agent` are single packages; and directories are created
only when they contain code.
