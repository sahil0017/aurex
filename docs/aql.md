# AQL reference

The Autonomous Query Language, as implemented. `HELP;` prints a shorter version.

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
  [MATCHING "words"] [NEAR [0.1, ...] | NEAR k] [WHERE condition] [REQUIRE EVIDENCE]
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
| `HISTORY k` | Every version |

### Searching by meaning

AUREX stores and compares embeddings but does not make them: compute them with a
model of your choice, and use the same one for claims and searches.

```
REMEMBER acme.mood = "customers are leaving" EMBEDDING [0.12, -0.40, ...];
RECALL * NEAR [0.10, -0.38, ...] WHERE confidence > 0.5 LIMIT 5;
RECALL * NEAR k12;                             -- claims like this one
RECALL * MATCHING "churn" NEAR [0.10, ...];    -- by words, meaning or both
```

- Relevance is the cosine similarity, and claims at 0 or below are left out. With
  `MATCHING` too, it is the average of both.
- The best 10 are returned unless `LIMIT` or `BUDGET` is given.
- Every embedding is compared, so none is missed. Claims without one are counted in
  a notice.
- All embeddings in a database have the same number of values, set by the first.
- An embedding belongs to the text. A revision that changes the value, note or
  evidence has none until it is given one; other revisions keep it.

## Branches

| Statement | Effect |
|---|---|
| `BRANCH name [FROM parent]` | Forks the parent, by default the current branch, and switches to it |
| `USE BRANCH name` | Switches. Merged and discarded branches can still be read |
| `INSPECT MERGE name` | Previews a merge and its conflicts |
| `MERGE name [PREFER BRANCH \| PREFER TARGET]` | Merges into the parent and closes the branch |
| `DISCARD BRANCH name` | Closes it without merging |

Branch names cannot be reused.

## Agents and tasks

| Statement | Effect |
|---|---|
| `REGISTER AGENT name [SANDBOXED]` | Adds an agent. Every database starts with `user` |
| `USE AGENT name` | Acts as another agent, unless the session is locked |
| `ASSIGN TASK "title" TO agent` | Creates a task |
| `RESUME t` | Takes it up and returns the last checkpoint. Only the assigned agent may |
| `CHECKPOINT t STATE "text"` | Saves progress. Needs `RESUME` in the same session |
| `COMPLETE t [RESULT "text"]` | Finishes it. Needs `RESUME` in the same session |

## Records

```
CREATE COLLECTION name WITH SCHEMA { field: TYPE [PRIMARY KEY] [NOT NULL]
  [REFERENCES other [ON REMOVE REFUSE | CASCADE | SET NULL]], ... }
DROP COLLECTION name
INSERT INTO name { field: value, ... }, ...
FIND RECORDS | field [AS name], ... IN name [WHERE condition]
  [GROUP BY field, ... [HAVING condition]] [ORDER BY field [ASC | DESC]]
  [LIMIT n] [OFFSET n]
UPDATE name SET field = value, ... WHERE condition | ALL
REMOVE FROM name WHERE condition | ALL
CREATE [UNIQUE] INDEX index ON name (field, ...)
DROP INDEX index ON name
```

Types are `TEXT`, `INT` (64-bit), `FLOAT`, `BOOL`, `TIMESTAMP` and `UUID`. Each
collection has one primary key, of type `TEXT`, `INT`, `TIMESTAMP` or `UUID`.
`DECIMAL` is not supported yet, so store money as an integer of the smallest unit.

Records can be changed only from the main branch.

### References

A `REFERENCES` field holds the primary key of a record in another collection, or in
the same one. The record must exist when the statement ends. Removing a record that
others refer to is refused by default; `CASCADE` removes them too, and `SET NULL`
clears their reference.

Follow a reference with a dot, to any depth, in the fields, `WHERE` and `ORDER BY`:

```
FIND id, customer.name, customer.region.name IN orders WHERE customer.tier = 1
```

If a reference is missing, so is everything reached through it. There is no general
`JOIN` yet.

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

`FILL` gives existing records a value. It is not a default for later ones. A `NOT NULL`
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
`IS NOT NULL`, `AND`, `OR`, `NOT` and parentheses. As in SQL, comparing with a
missing value is neither true nor false, so the row is not selected, even under
`NOT`.

## Access

```
CREATE TOKEN FOR agent
REVOKE TOKENS FOR agent
LIMIT AGENT agent TO n STATEMENTS PER MINUTE, n SECONDS
LIMIT AGENT agent NONE
```

A token lets an agent [log in over a network](connecting.md#over-a-network). It is shown
once and cannot be read again. An agent can have several, which helps when replacing one.
`REVOKE TOKENS` removes them all, and open sessions are refused from their next request.

`LIMIT AGENT` takes either limit or both, and replaces earlier ones. The statements are
counted over all of an agent's sessions, and the allowance refills steadily. `COMMIT` is
never refused for lack of it. The seconds apply to each statement and to each transaction
as a whole. Time spent waiting for another session's transaction does not count.

These, and `BACKUP`, are refused in a session that is locked to an agent, which includes
every session over the network or MCP. `INSPECT AGENTS` shows tokens and limits.

## Backup

`BACKUP TO "folder"` writes a copy of the database as it is at that moment, while others
read and write. The folder must be empty or not exist, and is on the server's computer.
Open the copy like any database. It includes tokens, and is encrypted if the database is.

## Inspecting

`INSPECT` followed by `AGENTS`, `BRANCHES`, `TASKS`, `CONFLICTS`, `DECISIONS`,
`SOURCES`, `COLLECTIONS`, `GRAPH`, `ENTITIES`, `ROUTER`, or `DATABASE`, which verifies the whole of storage.

`INSPECT ENTITIES` lists what the relations connect, with the most connected first, up to
1,000.

`INSPECT ROUTER` shows which routes queries have taken since the database was opened,
their average time, and what is held in memory.

## Differences from the original plan

The syntax in the original product plan was a proposal. `EXECUTE`, `REASON`, `EXPLORE`,
`GRANT`, `PARTITION` and `DISTRIBUTE` do not exist yet. `DECIDE`, `WHY`,
`IMPACT`, `HISTORY`, `CONFIRM`, `EMBED`, `NEAR` and `AS OF` are additions.
