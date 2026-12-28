# AQL reference

The Autonomous Query Language, as implemented. `HELP;` prints a shorter version.
Part of [SQL](sql.md) works too, wherever AQL does.

## Basics

- Statements end with `;`. Keywords are case-insensitive; names are case-sensitive.
- Text goes in single or double quotes. Double a quote to include it: `'it''s'`.
- Names with spaces or symbols are quoted: `"Acme Corp".revenue`. Hyphens may join
  words: `research-01`.
- Times are quoted: `"2026-01-31"` or `"2026-01-31T09:00:00Z"`. Without a zone they
  are UTC.
- `--` starts a comment.
- `$1` and `$name` are [parameters](#parameters).
- Claims have ids such as `k12`, and tasks such as `t7`.

If any statement in a batch has a syntax error, none runs. Otherwise each commits
by itself, and the batch stops at the first error. Between `BEGIN` and `COMMIT`,
statements succeed or fail together: any error rolls back all of them, including
changes of agent and branch.

### Working at the same time

A session inside `BEGIN` makes others that want to write wait until it ends. Reading never
waits. If a transaction takes a while, for example because an agent thinks between
statements, use `BEGIN CONCURRENT`:

```
BEGIN CONCURRENT;
FIND n IN stock WHERE id = 7;
UPDATE stock SET n = 4 WHERE id = 7;
COMMIT;
```

It works on the database as it was at `BEGIN CONCURRENT`, plus its own changes. `COMMIT`
runs its statements again on the database as it is by then. If each gives the same result as
before, they are saved together. If not, because others changed something they depend on,
nothing is saved and `COMMIT` says so: run the whole transaction again. In Go, that error is
`aurex.ErrConflict`.

- Read what your changes depend on inside the transaction, as above. What was read before
  it, or worked out elsewhere, is not checked.
- Claims and tasks keep the ids they were given.
- Each statement runs twice, so `BEGIN` is faster for loading data.
- `EXPLAIN` and `INSPECT DATABASE`, `ROUTER` and `MODEL` are not compared. `CREATE TOKEN` and
  `EMBED WITH` cannot be used.

### Parameters

A parameter stands for quoted text, a number, `TRUE`, `FALSE`, `NULL` or an embedding.
Its value is given beside the statement, and is never read as AQL, so values from users
or other programs need no quoting:

```go
s.Exec(`FIND RECORDS IN customers WHERE name = $1 AND tier = $2`, name, 3)
s.Exec(`RECALL $who NEAR $v`, map[string]any{"who": subject, "v": embedding}) // []float32
```

Over MCP, give them in `params`. The same parameter can be used many times. It is an
error to leave one without a value, or to give a value that is not used. As with quoted
text, a text value can also be a name: `WHERE $1 = 5` compares the field that `$1` names,
so take care not to let others choose a value used there. The shell has no parameters.

## Knowledge

```
REMEMBER subject.attribute = value [clauses]
REMEMBER subject.attribute HAS value [clauses]
```

Use `=` when there is one true value, so differing claims are disputed. Use `HAS`
when there can be many.

| Clause | Meaning |
|---|---|
| `AS FACT`, `OBSERVATION`, `HYPOTHESIS`, `INFERENCE` | Kind. Default: inference with `DERIVED FROM`, otherwise observation |
| `CONFIDENCE n` | 0 to 1. The default depends on the kind |
| `SOURCE "s"` | Default: the agent |
| `EVIDENCE "e", ...` | Quotations, links or references |
| `DERIVED FROM k1, ...` | Premises, which must be active or disputed |
| `VALID FROM "t"`, `VALID UNTIL "t"` | Period of validity; the end is excluded |
| `NOTE "n"` | Free text |
| `EMBEDDING [0.1, -0.2, ...]` | Position in meaning, from your own model. See [Searching by meaning](#searching-by-meaning) |

| Statement | Effect |
|---|---|
| `REVISE k [TO value] [clauses] [BECAUSE "why"]` | Changes the claim. Clauses not given keep their value. What rests on it becomes stale |
| `VALIDATE k` | Records that `k` still follows from its premises as they are now |
| `EMBED k AS [0.1, ...]` | Gives the claim's present text an embedding. The claim is unchanged, so nothing becomes stale |
| `CONFIRM k [BECAUSE "why"]` | It proved right: trust in its source rises |
| `INVALIDATE k [AS WRONG] [BECAUSE "why"]` | Withdraws it. `AS WRONG` lowers trust in its source |
| `DECIDE "what" BECAUSE k, ... [NOTE "n"]` | Records a decision. Decisions cannot be revised, only invalidated |
| `RECONCILE s.a` | Lists disputed claims and suggests one. Changes nothing |
| `RECONCILE s.a PREFER k [BECAUSE "why"]` | Invalidates the claims that contradict `k` |

### Reading

```
RECALL * | subject | subject.attribute
  [MATCHING "words"] [NEAR "text" | [0.1, ...] | k [APPROXIMATE]] [WHERE condition] [REQUIRE EVIDENCE]
  [INCLUDE STALE | INCLUDE ALL]
  [VALID AT "time"] [AS OF "time" | AS OF k]
  [BUDGET n TOKENS] [LIMIT n]
```

Results are ordered by confidence, multiplied by relevance if `MATCHING` or `NEAR` is
given.
`MATCHING` finds claims containing any of the words, ignoring case, in the subject,
attribute, value, note or evidence. Relevance is the share of the words found, with
words that fewer of the matching claims contain counting for more.
`BUDGET` fills the space with the best claims that fit.

`AS OF` returns what was *known* at a time; `VALID AT` returns what is known now
about what was *true* at a time. `AS OF k` returns what was known when `k` was made,
on the branch where it was made.

Fields for `WHERE`: `id`, `subject`, `attribute`, `value`, `kind`, `confidence`,
`source`, `agent`, `state`, `note`.

| Statement | Shows |
|---|---|
| `WHY k [AS OF ...]` | The claim and everything it rests on |
| `IMPACT k` | Everything that rests on it |
| `HISTORY k` | Every version, except those [pruned](#pruning-history) |

### Searching by meaning

Meaning is compared through embeddings, which a model makes. AUREX can ask one that runs in
[Ollama](https://ollama.com) on your computer. Get a model made for embeddings, such as
`ollama pull all-minilm`, which is small, and name it once for the database:

```
EMBED WITH "all-minilm";
REMEMBER acme.mood = "customers are leaving";
RECALL * NEAR "people cancelling" LIMIT 5;
```

- Claims already there get embeddings too. It happens in the background, so writing never
  waits for the model. If the model cannot be reached, claims wait, and `INSPECT MODEL` shows
  how many and why.
- `NEAR "text"` first gives embeddings to claims that still wait, for up to 5 seconds. It
  needs the model, and cannot be used inside `BEGIN`.
- `AT "http://host:11434"` names another address. From a container, Ollama on the same
  computer is usually `http://host.docker.internal:11434`. The text of claims and searches is
  sent there, so choose one you trust.
- Embeddings of different models cannot be compared. `EMBED AGAIN WITH "model"` replaces all
  of them, including those you gave. `EMBED WITH NONE` stops making them.
- Sessions locked to an agent cannot choose the model, but can search with it.

You can also compute embeddings yourself, using the same model for claims and searches:

```
REMEMBER acme.mood = "customers are leaving" EMBEDDING [0.12, -0.40, ...];
RECALL * NEAR [0.10, -0.38, ...] WHERE confidence > 0.5 LIMIT 5;
RECALL * NEAR k12;                             -- claims like this one
RECALL * MATCHING "churn" NEAR [0.10, ...];    -- by words, meaning or both
```

- Relevance is the cosine similarity, and claims at 0 or below are left out. With
  `MATCHING` too, it is the average of both.
- The best 10 are returned unless `LIMIT` or `BUDGET` is given.
- Every embedding is compared, so none is missed, unless you allow it with
  [`APPROXIMATE`](#searching-very-many-embeddings). Claims without one are counted in a notice.
- All embeddings in a database have the same number of values, set by the first.
- An embedding belongs to the text. A revision that changes the value, note or
  evidence has none until it is given one, by you or the model; other revisions keep it.

#### Searching very many embeddings

```
RECALL * NEAR "people cancelling" APPROXIMATE LIMIT 5;
```

`APPROXIMATE` is quicker, but may miss claims that belong in the answer. Similar embeddings are
kept in groups, and only the groups most like the search are looked in.

- What it returns is right: each claim meets the conditions, has its exact confidence and
  relevance, and is in the right order. Only claims can be missing. If the groups hold too few
  that qualify, it looks in more of them, up to all.
- A notice says when an answer is approximate, and how many embeddings were compared. Notices
  of hidden claims then count only those looked at, and claims without an embedding are not
  counted.
- With fewer than 10,000 embeddings, or a subject, every one is compared as usual.
- Groups are held in memory and not saved. `aurex-cli serve` makes them in the background when it
  starts, which takes about a second for 50,000 embeddings of 384 numbers. A program that opens the
  database itself can call `db.Warm()`; otherwise the first such search has them made. Until they
  are ready, every embedding is compared.
- Embeddings beyond the memory set aside for them are still all read and compared.

## Branches

| Statement | Effect |
|---|---|
| `BRANCH name [FROM parent]` | Forks the parent, by default the current branch, and switches to it |
| `USE BRANCH name` | Switches. The claims of merged and discarded branches can still be read |
| `INSPECT MERGE name` | Previews a merge: claims, records and conflicts |
| `MERGE name [PREFER BRANCH \| PREFER TARGET]` | Merges into the parent and closes the branch |
| `DISCARD BRANCH name` | Closes it without merging |

Branch names cannot be reused.

## Agents and tasks

| Statement | Effect |
|---|---|
| `REGISTER AGENT name [SANDBOXED]` | Adds an agent. Every database starts with `user` |
| `USE AGENT name` | Acts as another agent, unless the session is locked |
| `ASSIGN TASK "title" TO agent \| ANYONE [when]` | Creates a task, for one agent or whoever takes it first |
| `NEXT TASK` | Takes up the most urgent task that is ready and returns it, with its last checkpoint |
| `RESUME t` | Takes up a certain one |
| `CHECKPOINT t STATE "text"` | Saves progress, and keeps the task for another lease |
| `COMPLETE t [RESULT "text"]` | Finishes it |
| `FAIL TASK t [BECAUSE "why"]` | It did not work. It is tried again later, unless it has no retries left |
| `RELEASE TASK t` | Gives it back, for another to go on from the last checkpoint |
| `ALTER TASK t [TO agent \| ANYONE] [when]` | Hands it over, or changes when it is done |
| `CANCEL TASK t [BECAUSE "why"]` | Ends it without a result |
| `RETRY TASK t` | Makes one that failed for good or was cancelled ready again |
| `HISTORY t` | Lists all that happened to it |

`CHECKPOINT`, `COMPLETE`, `FAIL TASK` and `RELEASE TASK` need the session that took the task.
`ALTER`, `CANCEL` and `RETRY` are refused to agents that are sandboxed or have limited
permissions.

`[when]` is any of these. `ALTER TASK` changes only those given, and `NONE` takes one away:

| Clause | Meaning |
|---|---|
| `PRIORITY n` | 0, unless given, to 1000. Higher goes first; then the earliest due; then the oldest |
| `AFTER t1, t2` | Not before these are complete. Their results come with the task |
| `START AT "time"` | Not before then |
| `DUE "time"` | Only decides the order. Nothing happens when it passes |
| `LEASE 5 MINUTES` | If its worker saves nothing for so long, another may take it. That counts as a failure |
| `RETRIES n` | How often to try again after a failure, 3 unless given. It waits 10 seconds, then twice as long each time, up to an hour |
| `EVERY 1 DAY` | When it is finished, or fails for good, the next one is made. Those missed meanwhile are not made up for |

Without `LEASE`, a task whose worker has died stays with its agent, which can `RESUME` it. Time
passes only as `NEXT TASK` looks: the database starts nothing by itself, so a worker has to ask.

## Records

What follows is AQL. The same records can be used with [SQL](sql.md), which also has views, triggers,
functions, `CASE`, window functions, and queries that combine records with knowledge, relations
and tasks.

```
CREATE COLLECTION name WITH SCHEMA { field: TYPE [PRIMARY KEY] [NOT NULL]
  [REFERENCES other [ON REMOVE REFUSE | CASCADE | SET NULL]], ... }
DROP COLLECTION name
INSERT INTO name { field: value, ... }, ...
FIND RECORDS | field [AS name], ... IN name [AS alias]
  [[LEFT] JOIN name [AS alias] ON condition] ... [WHERE condition]
  [GROUP BY field, ... [HAVING condition]] [ORDER BY field [ASC | DESC], ...]
  [LIMIT n] [OFFSET n]
UPDATE name SET field = value, ... WHERE condition | ALL
REMOVE FROM name WHERE condition | ALL
CREATE [UNIQUE] INDEX index ON name (field, ...)
DROP INDEX index ON name
```

A field can also be a calculation, such as `price * n` or `SUM(price * n) / COUNT(*)`, and a
condition can compare with what a query finds: `customer IN (FIND id IN customers WHERE tier =
1)`. `UNION [ALL]` joins the results of queries. [SQL](sql.md#arithmetic) has the details, which
are the same here.

Types are `TEXT`, `INT` (64-bit), `FLOAT`, `BOOL`, `TIMESTAMP` and `UUID`. Each
collection has one primary key, of type `TEXT`, `INT`, `TIMESTAMP` or `UUID`.
`DECIMAL(12, 2)` holds exact numbers, such as money, with up to 12 digits of which 2 come
after the point. The most is 18 digits. A value with more places is refused, not rounded.
Decimals are returned as text, such as `"12.50"`, because many programs would round a
number. They are accepted as numbers up to 15 digits, or as text. `SUM`, `MIN` and `MAX`
are exact, and `AVG` is a `FLOAT`. A `DECIMAL` cannot be the primary key.

Records can be changed on any open branch, which sees them as they were when it forked, with
its own changes. The records of a merged or discarded branch are not kept, so they cannot be
read there. All branches share the definitions of collections and indexes. Those can be changed
only from main, and not while an open branch has changed records in that collection. Open
branches that have changed no records then move up to the records as they are now.

### References

A `REFERENCES` field holds the primary key of a record in another collection, or in
the same one. The record must exist when the statement ends. Removing a record that
others refer to is refused by default; `CASCADE` removes them too, and `SET NULL`
clears their reference.

Follow a reference with a dot, to any depth, in the fields, `WHERE` and `ORDER BY`:

```
FIND id, customer.name, customer.region.name IN orders WHERE customer.tier = 1
```

If a reference is missing, so is everything reached through it.

### Joins

Following a reference is the shortest way from a record to the one it refers to. `JOIN` goes
the other way too, and combines collections on any condition:

```
FIND c.name, o.id, o.total IN customers AS c
  LEFT JOIN orders AS o ON o.customer = c.id AND o.total > 100
  WHERE c.tier = 1 ORDER BY c.name, o.total DESC
```

- `JOIN` gives each combination of records for which the condition is true. `LEFT JOIN` also
  keeps the records before it that match none, with every field of the joined one missing.
- A collection goes by its own name unless `AS` gives another, which it needs to be joined
  with itself. The name can be left out before a field that only one of them has. If a name
  is also that of a field, it means the collection.
- With `LEFT JOIN`, a condition after `ON` decides what matches, and one after `WHERE`
  decides which results are kept.
- `FIND RECORDS` returns the fields of all of them, named as in `c.name`.
- Without `ORDER BY`, results come in the order of the primary keys of the collections, as
  they are written.
- Up to 15 collections can be joined to the first.

The order in which they are written does not affect the speed. AUREX picks one, and for each
join either looks records up or reads them once into memory. `EXPLAIN` shows which. Joining
two large collections on something other than `=` compares every pair, which is slow.

### Totals and groups

```
FIND customer.name, COUNT(*), SUM(total) AS sales IN orders WHERE paid = TRUE
  GROUP BY customer.name HAVING sales > 100 ORDER BY sales DESC LIMIT 10
```

| Total | Result |
|---|---|
| `COUNT(*)` | The number of records |
| `COUNT(field)`, `COUNT(DISTINCT field)` | How many have a value, or how many different values there are |
| `SUM(field)` | `INT` or `FLOAT`, like the field. An error if it does not fit |
| `AVG(field)` | Always `FLOAT` |
| `MIN(field)`, `MAX(field)` | Any type |

Totals ignore missing values. Of no values at all, counts are 0 and the others are
missing. Records with a missing value in `GROUP BY` form a group of their own.

Without `GROUP BY`, all the records are one group. Any other field that is returned must
be in `GROUP BY`. `WHERE` chooses records and `HAVING` chooses groups. Groups come in the
order of their `GROUP BY` values unless `ORDER BY` says otherwise. `AS` names can be used
in `HAVING` and `ORDER BY`.

### Changing fields

```
ALTER COLLECTION c ADD FIELD f: TYPE [NOT NULL] [REFERENCES ...] [FILL value]
ALTER COLLECTION c RENAME FIELD f TO g
ALTER COLLECTION c DROP FIELD f
```

`FILL` gives existing records a value. `DEFAULT value` after the type does that too, and is
also used for later ones that leave the field out. A `NOT NULL`
field needs it unless the collection is empty. A field used by an index cannot be dropped
until the index is. The primary key can be renamed but not dropped.

The type of a field cannot be changed. Add another field instead.

These statements read every record, and all but a few write them again, in one
transaction that must fit in memory. Claims that rest on a record become stale if its
content changes, which includes the name of a field that has a value.

### Indexes

An index is used when conditions joined by `AND` fix its first fields with `=` or
`IS NULL`, optionally followed by a range on the next field. `OR`, `IN`, `!=` and
text searches do not use one. Reference fields are indexed automatically. In a
`UNIQUE` index, records with a missing value never count as duplicates.

Indexes affect speed only: results and their order are the same without them.
They hold the first 128 bytes of long text.

`INSPECT ADVICE` lists the indexes that would have helped what has run since the database was
opened, with the one that saves the most reading first. It counts reads that went through at
least 200 records and kept a tenth or less. Each index also makes writing slower, so make those
that are worth it. Nothing is made by itself.

### Knowledge that rests on records

Claims and decisions can rest on records as well as on other claims:

```
REMEMBER acme.health = "good" DERIVED FROM k4, customers(42)
```

If that record changes or is removed, the claim becomes stale, as does everything
resting on it, and the `UPDATE` or `REMOVE` lists them. `IMPACT customers(42)` shows
them beforehand, `WHY` shows the record, and `VALIDATE` accepts its new content.
Records keep no history, so `AS OF` shows such claims as if the record was unchanged.

## Explaining

`EXPLAIN` before `FIND`, `RECALL`, `TRACE`, `PATH`, `UPDATE` or `REMOVE` shows how it would run
without running it, and suggests an index if it would read a whole collection.
`EXPLAIN ANALYZE` before `FIND`, `RECALL`, `TRACE` or `PATH` also runs it, and shows the number of
records and the time for each step.

Estimates come from counting index entries, up to 1,000. Beyond that they are worked out
from the shape of the index, and shown as "about". There are no statistics to refresh.

An index is passed over if it leads to more than about a fifth of a collection, since
reading everything is then faster. `EXPLAIN` says so.

## Relations

```
CONNECT src TO dst AS relation [WEIGHT w] [WITH { k: "v", ... }]
DISCONNECT src FROM dst AS relation
TRACE FROM entity [VIA relation, ...] [OUTGOING | INCOMING | BOTH] [DEPTH n]
  [MIN WEIGHT w] [LIMIT n]
PATH FROM src TO dst [VIA relation, ...]
```

`TRACE` lists what can be reached, nearest first, to a depth of 3 unless given.
Each comes with the relation that led to it, as `from` and `to`.
`PATH` finds a path with the fewest relations. Relations are not branched.

## Conditions

`=`, `!=`, `<`, `<=`, `>`, `>=`, `CONTAINS "text"` (ignores case), `IS NULL`,
`IS NOT NULL`, `STARTS WITH "text"`, `ENDS WITH "text"`, `LIKE "pattern"` (ignores case; `%`
stands for any text and `_` for one character), `IN (v, ...)`, `BETWEEN a AND b`, `AND`, `OR`,
`NOT` and parentheses. `NOT` can also go before `IN`, `BETWEEN` and `LIKE`.

For records, the first six can compare a field with another: `WHERE shipped < paid`. A name
there is a field, so text needs its quotes. Both must have the same type, or be numbers.
A `DECIMAL` cannot be compared with a `FLOAT`, which would not be exact.
 As in SQL, comparing with a
missing value is neither true nor false, so the row is not selected, even under
`NOT`.

## Actions outside the database

```
START ACTION "name" FOR t7 [AGAIN]
FINISH ACTION "name" FOR t7 [RESULT "text"]
FAIL ACTION "name" FOR t7 [BECAUSE "why"]
INSPECT ACTIONS [FOR t7]
```

These keep a resumed task from repeating what it did outside, such as sending an email.
The session must have resumed the task. `START ACTION` returns one row, and the action may
be done only if `perform` is true:

| `state` | `perform` | Meaning |
|---|---|---|
| `started` | true | It is new, or failed before. Do it, then use `FINISH ACTION` or `FAIL ACTION` |
| `finished` | false | It was done. `result` has what was saved |
| `unsure` | false | It was started and never ended, so it may or may not have happened. Find out, then use `FINISH ACTION`, or `AGAIN` to repeat it |

`key` is the same for every attempt at an action and unique to it. Pass it to services that
take an idempotency key, and repeating is harmless. `START ACTION` cannot be used inside
`BEGIN`, since it must be saved before you act. The others can, for example with
`CHECKPOINT`.

## Access

```
CREATE TOKEN FOR agent
CREATE TOKEN TO COPY
REVOKE TOKENS TO COPY
CREATE TOKEN TO HOST TENANTS
REVOKE TOKENS TO HOST TENANTS
REVOKE TOKENS FOR agent
LIMIT AGENT agent TO n STATEMENTS PER MINUTE, n SECONDS, n MB
LIMIT AGENT agent NONE
REVOKE ALL FROM agent
GRANT READ, WRITE ON target, ... TO agent
REVOKE READ, WRITE ON target, ... FROM agent
GRANT ALL TO agent
```

A token lets an agent [log in over a network](connecting.md#over-a-network). It is shown
once and cannot be read again. An agent can have several, which helps when replacing one.
`REVOKE TOKENS` removes them all, and open sessions are refused from their next request.

`LIMIT AGENT` takes any of the three limits, and replaces earlier ones. The statements are
counted over all of an agent's sessions, and the allowance refills steadily. `COMMIT` is
never refused for lack of it. The seconds apply to each statement and to each transaction
as a whole. Time spent waiting for another session's transaction does not count.

The space, in `MB` or `GB`, is what the agent may add to the database from when it is first
given such a limit, less what it removes. It is counted in whole pages, with indexes and
history. A statement that would go beyond it is refused, while reading and removing still
work. Removing records frees space only when whole pages become empty.

### Permissions

An agent may do everything until `REVOKE ALL FROM` it. From then on it may do only what is
granted:

```sql
REGISTER AGENT support;
REVOKE ALL FROM support;
GRANT READ ON orders TO support;
GRANT READ, WRITE ON tickets, KNOWLEDGE TO support;
```

A target is a collection, `KNOWLEDGE` for all claims and decisions, or `RELATIONS` for what
`CONNECT` makes. Quote the name of a collection that is called one of these.

- Reading is checked however a collection is reached: by a join, a reference such as
  `customer.name`, or a query within another.
- `UPDATE` and `REMOVE` need `READ` as well as `WRITE`, unless they are for `ALL` records and
  take nothing from other fields, since what they match tells what is there.
- A claim can rest only on records that its agent may read. `WHY` hides the content of others.
- Such an agent can make branches, and discard its own. It can work on its own tasks, and sees
  only itself in `INSPECT AGENTS`. It cannot merge, or change collections, agents or
  permissions.
- Removing a record can also remove or change those that refer to it, as their collection
  says, and adding one with a reference tells whether that record exists. Neither needs a
  permission for the other collection.
- Dropping a collection ends what was granted on it.

Permissions cannot be taken from the agent `user`, which looks after the database. They hold a
session to its agent, so lock it with `-agent`, or let it log in with a token. Whoever can read
the files is not held back; see [Agents](agentic.md#agents).

A database that uses permissions, space limits, [tenants](#tenants), the task
queue, views, triggers, `DEFAULT`, `CHECK` or a primary key of several fields gets data format 4, which 0.4.1 and earlier refuse, as they would ignore them.

These, and `BACKUP`, are refused in a session that is locked to an agent, which includes
every session over the network or MCP. `INSPECT AGENTS` shows tokens, limits and permissions.

## Tenants

A tenant is a database within the database, for one customer, project or team. It has its own
agents, claims, branches, tasks, collections and relations. The same names in two tenants have
nothing to do with each other, and no statement in one can reach another.

```
CREATE TENANT tenant
LIMIT TENANT tenant TO n STATEMENTS PER MINUTE, n SECONDS, n MB
LIMIT TENANT tenant NONE
DROP TENANT tenant
INSPECT TENANTS
USE TENANT tenant | NONE
```

```sql
CREATE TENANT acme;
LIMIT TENANT acme TO 6000 STATEMENTS PER MINUTE, 30 SECONDS, 2 GB;
USE TENANT acme;
REGISTER AGENT bot;
CREATE TOKEN FOR bot;
USE TENANT NONE;
```

There are three ways in:

- **A token** made inside a tenant leads into it, with the same address and port as for others.
  This is the one to give to a tenant's own programs.
- `aurex-cli -db DIR -tenant acme`, also with `-agent` and `mcp`, stays in the tenant.
- `USE TENANT` moves the owner's session in and, with `NONE`, back out. It cannot be used
  inside `BEGIN` or in a locked session.

The limits are for all of a tenant's agents together, and each agent can have its own as well.
Space is everything the tenant holds, in whole pages. A new one takes about 0.15 MB. Embeddings
that a model adds in the background are counted, but not refused.

What tenants share:

- **The turn to write.** `BEGIN` in one makes writers in all wait. `BEGIN CONCURRENT` does not,
  and a limit in `SECONDS` ends one that takes too long.
- **Files, encryption key and backups.** `BACKUP` copies every tenant in the same database, so it is refused inside
  one. Whoever can read the files can read them all.
- **Memory** for recently used data and for embeddings.

`DROP TENANT` removes everything in it and ends its sessions. Its tokens never work again, even
if another tenant gets the name. After a restart, a tenant's claims that still wait for an
embedding get it once the tenant is used.

### Tenants on other servers

When one server is too small for all tenants, some can live on another. That is a database of its own
with its own server or [cluster](connecting.md#several-servers), called a shard. How to set one up is in
[Tenants on several servers](connecting.md#tenants-on-several-servers).

```
ADD SHARD shard AT "address"
CREATE TENANT tenant ON shard
DROP SHARD shard
INSPECT SHARDS
```

- `ADD SHARD` for one that exists changes its address, for example after its token was replaced.
- `LIMIT TENANT`, `DROP TENANT` and `INSPECT TENANTS` are used as for any tenant, in the database that has
  the list. The first two need the shard to be there, and cannot be used inside `BEGIN`.
- `USE TENANT` works only for tenants in the same database. For the others, start with `-tenant`.
- `DROP SHARD` is refused while tenants are on it.

## Backup

`BACKUP TO "folder"` writes a copy of the database as it is at that moment, while others
read and write. The folder must be empty or not exist, and is on the server's computer.
Open the copy like any database. It includes tokens, and is encrypted if the database is.

To keep a copy that stays up to date, see
[Keeping a copy up to date](connecting.md#keeping-a-copy-up-to-date). `CREATE TOKEN TO COPY` makes a
token for doing so from another computer. It cannot log in, and tokens for agents cannot copy.
`INSPECT COPIES` lists who follows at present, and how many transactions behind each is. On a copy, it
says whether that is connected. All of
these are for the owner, outside any tenant.

## Saving space

### Pruning history

Every version of a claim is kept. `PRUNE HISTORY BEFORE "2026-01-01"` gives up those that had
been replaced by then. Claims, branches and merges stay exactly as they are. What is lost is
`AS OF` an earlier time, which is refused from then on, and part of `HISTORY`. Each claim
keeps its first version, so who made it and when stays known. It cannot be undone, and is
refused in a session that is locked to an agent. It also gives up what `HISTORY` tells of tasks
from before then.

### Making the file smaller

Space that is no longer used is used again, but the file does not shrink by itself. While
nothing has the database open:

```
aurex-cli -db DIR compact
```

Collections made before 0.3.0 also get shorter keys then, unless an open branch has records
of its own. It writes a full copy beside the database and then swaps them in one step, so an interruption
leaves the database as it was. It needs that much free space meanwhile.

## Inspecting

`INSPECT` followed by `AGENTS`, `BRANCHES`, `TASKS`, `CONFLICTS`, `DECISIONS`,
`SOURCES`, `COLLECTIONS`, `VIEWS`, `TRIGGERS`, `GRAPH`, `ENTITIES`, `ROUTER`, `MODEL`, `TENANTS`,
[`ADVICE`](#indexes), or `DATABASE`, which verifies the whole of storage.

`INSPECT ENTITIES` lists what the relations connect, with the most connected first, up to
1,000.

`INSPECT ROUTER` shows which routes queries have taken since the database was opened,
their average time, and what is held in memory.

## Differences from the original plan

The syntax in the original product plan was a proposal. `EXECUTE`, `REASON`, `EXPLORE`,
`POLICY`, `PARTITION` and `DISTRIBUTE` do not exist yet. `DECIDE`, `WHY`,
`IMPACT`, `HISTORY`, `CONFIRM`, `EMBED`, `NEAR` and `AS OF` are additions.
