# Knowledge, branches and tasks

Most databases store what was written. AUREX also tracks **why it was believed,
and whether it still can be**. This page explains the ideas; [aql.md](aql.md) has
the full syntax.

## A worked example

```sql
REMEMBER acme.revenue_growth = 0.20 AS FACT
  SOURCE "annual report" EVIDENCE "p. 12";                       -- k1
REMEMBER acme.market = "expanding" DERIVED FROM k1 CONFIDENCE 0.8; -- k2
DECIDE "Enter the Acme market" BECAUSE k2;                         -- k3

REVISE k1 TO 0.05 BECAUSE "restated accounts";
-- note: now stale: k2, k3

WHY k3;
-- k3      DECISION "Enter the Acme market"  stale: k2 is stale
--   k2    acme.market = "expanding"         stale: k1 was revised
--     k1  acme.revenue_growth = 0.05        active

RECALL acme.revenue_growth AS OF k3;
-- acme.revenue_growth = 0.2      what was believed when the decision was made
```

One figure changed, and the database knows that a conclusion and a decision no
longer stand. No agent had to remember to check.

## Claims

A claim is a subject, an attribute and a value, with a kind, confidence, source,
evidence, period of validity and the claims it was derived from. Every change adds
a version; nothing is overwritten.

| Kind | Rule | Default confidence |
|---|---|---|
| `FACT` | Needs evidence, and may rest only on facts and observations | 0.95 |
| `OBSERVATION` | Default | 0.8 |
| `INFERENCE` | Must say what it is derived from | 0.6 |
| `HYPOTHESIS` | Never conflicts with other claims | 0.3 |

The fact rule stops a guess from becoming "known" by being repeated.

## State

| State | Meaning | Shown by `RECALL` |
|---|---|---|
| active | Can be relied on | Yes |
| disputed | Another active claim gives a different value for the same thing | Yes, marked |
| stale | Something it rests on was revised, withdrawn, expired or is itself stale | With `INCLUDE STALE` |
| pending, expired | Outside its period of validity | With `INCLUDE ALL` |
| invalidated | Withdrawn | With `INCLUDE ALL` |

State is worked out on reading and never stored, so it cannot be out of date. To
restore a stale claim, check it against its premises and `VALIDATE` it, or `REVISE`
it. Repair starts at the root: a claim cannot be validated on a stale premise.

## Confidence and trust

```
confidence shown = the author's confidence × trust in the source × lowest confidence among premises
trust            = (confirmed + 4) / (confirmed + wrong + 4)
```

A new source starts at full trust and loses it as its claims prove wrong
(`INVALIDATE ... AS WRONG`). A claim that names no source is attributed to its
agent, so agents build a track record too. These are simple, explainable scores,
not calibrated probabilities.

## Branches

A branch sees its parent as it was when it forked. `MERGE` stops, changing
nothing, if it finds:

- **an edit conflict:** both sides changed the same claim;
- **a contradiction:** the branch says something the parent now says otherwise;
- **a changed premise:** the branch reasoned from something the parent has since
  revised, even though the two sides edited different claims.

Resolve them on the branch, or choose a side. `PREFER BRANCH` invalidates the
parent's contradicting claims, and conclusions with changed premises arrive marked
stale. `PREFER TARGET` drops the branch's conflicting claims and whatever rests on
them. `INSPECT MERGE` shows the outcome first.

Tasks and records are not branched. A claim can rest on a record, as in
`DERIVED FROM customers(42)`, and becomes stale when that record changes.

## Agents

A sandboxed agent can read everything but change only branches it created. A
trusted agent reviews its work and merges it.

**Agent names are not authenticated.** A session opened with `-agent` is locked to
that agent, which contains a model's mistakes. It is no protection against someone
who can run the CLI or read the files. To keep an agent away from both, let it
[log in over the network](connecting.md#over-a-network) instead.

`LIMIT AGENT researcher TO 600 STATEMENTS PER MINUTE, 5 SECONDS` holds back an agent that
runs away. The first counts all its sessions together. The second applies to each
statement, and to each transaction as a whole.

## Tasks

A task keeps its last checkpoint. `RESUME` returns it and shuts out any earlier
session holding the task, so a worker that was slow rather than dead cannot
overwrite its replacement's progress. Save findings and progress together:

```sql
BEGIN;
REMEMBER acme.ceo = "J. Doe" SOURCE "page 9";
CHECKPOINT t1 STATE "finished page 9";
COMMIT;
```

After a crash either both are there or neither is. This covers only work inside
the database: an email sent just before a crash may be sent again.

## Connecting an AI agent

```sh
aurex-cli -db mydb -c 'REGISTER AGENT researcher SANDBOXED'
claude mcp add aurex -- /path/to/aurex-cli -db /path/to/mydb -agent researcher mcp
```

The agent gets one tool, `aurex_query`, described with the language summary. Any
MCP client that can start a local command can be configured the same way. Only
one process can open a database, so to use several agents or a shell at once, keep
a server running in another terminal:

```sh
aurex-cli -db mydb serve
```

The commands above then connect to it by themselves. Start the server first: an
agent that is already running with the database open blocks it. The server uses a
socket file that only your user can access, and no network port unless you give it
one with `-listen`. A client that
leaves a transaction open for 30 seconds without activity loses it, because it
would stop everyone else from writing.

## Limits

- `MATCHING` compares words. `NEAR` compares meanings, but the embeddings must come
  from you; an agent connected over MCP cannot usually compute them itself.
- Contradictions are found only between claims with the same subject and
  attribute. `acme.ceo` and `"Acme Inc".chief_executive` are unrelated to AUREX.
- `RECALL` reads short headers first and then only the claims it is likely to return,
  so give it a `LIMIT` or `BUDGET`. Combining `MATCHING` with `WHERE` reads every claim
  whose header could qualify, and `RECALL *` still checks every header.
- `INSPECT CONFLICTS` and `DECISIONS` read every claim.
- Token counts are estimates of about four bytes per token.
- History is never pruned.
