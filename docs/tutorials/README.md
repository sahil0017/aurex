# AUREX tutorials

Start with the first. The others stand on their own, and need only Docker.

| Tutorial | What you learn |
|---|---|
| [AQL in ten steps](1-aql.md) | Knowledge, staleness, search, records, branches, tasks and relations |
| [A Python app in Docker](2-python-app.md) | A small shop with transactions and error handling |
| [An agent you can review](3-review-an-agent.md) | A sandboxed agent, a merge with a contradiction, and trust in sources |
| [A worker that survives a crash](4-crash-safe-worker.md) | Findings and progress saved together |
| [Search by meaning](5-search-by-meaning.md) | Plain text through a local model, or your own embeddings |
| [Protect your data](6-protect-your-data.md) | Schemas, unique values, references and transactions |

Ids such as `k1` may differ from those shown: use the ones that AUREX prints.

## AQL at a glance

| To | Write |
|---|---|
| Save, change or withdraw a claim | `REMEMBER a.b = 1` · `REVISE k1 TO 2` · `INVALIDATE k1` |
| Read claims | `RECALL a` · `RECALL a.b` · `RECALL * WHERE confidence > 0.5` |
| Fit a prompt | `RECALL a BUDGET 500 TOKENS` |
| Understand | `WHY k1` · `IMPACT k1` · `HISTORY k1` |
| Look back | `RECALL a AS OF "2026-06-30"` · `RECALL a AS OF k3` |
| Decide or confirm | `DECIDE "x" BECAUSE k1` · `CONFIRM k1` · `VALIDATE k2` |
| Records | `INSERT INTO` · `FIND … IN` · `UPDATE … SET` · `REMOVE FROM` |
| Branches | `BRANCH x` · `USE BRANCH main` · `MERGE x` · `DISCARD BRANCH x` |
| Look around | `INSPECT COLLECTIONS`, `TASKS`, `AGENTS`, `BRANCHES`, `CONFLICTS` or `SOURCES` |
| Check storage | `INSPECT DATABASE` |

## If something goes wrong

| Message | What to do |
|---|---|
| `permission denied` on `aurex.sock` | Run your app as root or user id 1000 |
| `No such file or directory` when connecting | Start the AUREX container first, and mount the same volume |
| `chmod /data/aurex.sock.new: invalid argument` | Use a named volume (`-v mydb:/data`), not a folder on a Mac |
| `rolled back after 30s without activity` | Keep transactions short: an idle one is undone, so that others can write |

More: [AQL reference](../aql.md) · [Using AUREX in your projects](../connecting.md) ·
[Ideas behind it](../agentic.md)
