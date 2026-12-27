# AQL in ten steps

Start a database, if you have not yet:

```sh
docker run -d --name mydb --restart unless-stopped -v mydb:/data sahil0012/aurex
```

Open a shell with `docker exec -it mydb aurex-cli -db /data`.

Run these in order in the shell, on a new database. Claims get ids such as `k1`. Numbers can
be skipped, so if yours differ, use the ones that AUREX prints.

## 1. Save knowledge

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

## 2. Change a fact, and see what falls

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

## 3. Settle a contradiction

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

## 4. Search

By words, and by conditions:

```sql
RECALL * MATCHING "press ceo" LIMIT 5;
RECALL * WHERE confidence >= 0.5 AND source = "press release";
```

By meaning. AUREX compares embeddings but does not make them, so use a model of your choice.
These have three numbers to keep the example short; real ones have hundreds:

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

## 5. Records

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

Follow a reference with a dot, instead of writing a join:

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

## 6. Indexes and EXPLAIN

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

## 7. Knowledge that rests on records

```sql
REMEMBER acme.health = "good" DERIVED FROM customers(1);
UPDATE customers SET tier = 3 WHERE id = 1;
```

```text
remembered k10: acme.health = "good" (inference, confidence 0.60)
updated 1 record
note: now stale: k10
```

## 8. Branches

Try an idea without touching what others see:

```sql
BRANCH what_if;
REMEMBER bolt.plan = "expand to the EU" AS HYPOTHESIS;
INSPECT MERGE what_if;
MERGE what_if;
```

A merge stops, changing nothing, if the two sides contradict each other, or if the branch
reasoned from something that has since changed. `DISCARD BRANCH name;` drops a branch.

## 9. Tasks that survive a crash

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

## 10. Relations

```sql
CONNECT acme TO bolt AS supplies;
CONNECT bolt TO core AS supplies;
TRACE FROM acme VIA supplies DEPTH 2;
PATH FROM acme TO core;
```

The [AQL reference](../aql.md) has everything
else.
