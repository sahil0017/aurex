# An agent you can review

Start a database, if you have not yet:

```sh
docker run -d --name mydb --restart unless-stopped -v mydb:/data sahil0012/aurex
```

A sandboxed agent works on a branch, and nothing reaches the main branch until you merge it.
Register it:

```sh
docker exec mydb aurex-cli -db /data -c 'REGISTER AGENT scout SANDBOXED'
docker exec -it mydb aurex-cli -db /data -agent scout
```

The second command opens a shell as the agent. An AI agent connected over MCP sends the same
statements:

```sql
BRANCH market_study;
REMEMBER zenith.customers = 5000 SOURCE "blog post" CONFIDENCE 0.5;
REMEMBER zenith.size = "small" DERIVED FROM k2;
```

Meanwhile you learn something else. In your own shell:

```sql
REMEMBER zenith.customers = 90000 SOURCE "annual report" CONFIDENCE 0.9;
INSPECT MERGE market_study;
```

```text
remembered k4: zenith.customers = 90000 (observation, confidence 0.90)
ID  CLAIM                    KIND         CONFIDENCE  STATE   SOURCE
k2  zenith.customers = 5000  observation  0.5         active  blog post
k3  zenith.size = "small"    inference    0.3         active  agent:scout
2 claims would be merged
note: contradiction conflict: k2 (zenith.customers = 5000) contradicts k4 (zenith.customers = 90000) on main
```

The two disagree, so `MERGE market_study;` would stop. Keep your side, and see the result:

```sql
MERGE market_study PREFER TARGET;
RECALL zenith;
```

```text
merged 0 claims from market_study into main; now on main
note: dropped from the branch: k2, k3
ID  CLAIM                     KIND         CONFIDENCE  STATE   SOURCE
k4  zenith.customers = 90000  observation  0.9         active  annual report
1 claim
```

The agent's figure was dropped, along with the conclusion that rested on it. `PREFER BRANCH`
would keep the agent's side instead.

**Judge your sources.** When a claim turns out wrong, say so, and its source loses trust. Other
claims from that source then show a lower confidence:

```sql
REMEMBER orion.ceo = "A. Poe" SOURCE "rumour site";
REMEMBER orion.city = "Oslo" SOURCE "rumour site";
INVALIDATE k5 AS WRONG BECAUSE "denied by the company";
RECALL orion;
```

```text
remembered k5: orion.ceo = "A. Poe" (observation, confidence 0.80)
remembered k6: orion.city = "Oslo" (observation, confidence 0.80)
invalidated k5
ID  CLAIM                KIND         CONFIDENCE  STATE   SOURCE
k6  orion.city = "Oslo"  observation  0.64        active  rumour site
1 claim
note: 1 claim hidden as invalidated; INCLUDE ALL shows everything
```
