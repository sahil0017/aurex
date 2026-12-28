# SQL

AUREX understands most of the SQL that programs use to query and change data. The statements below can be used anywhere AQL can: in the
shell, from [other programs](connecting.md), with parameters, and in the same batch or
transaction as AQL. They do the same work as their AQL counterparts, and tables and
collections are the same thing.

```sql
CREATE TABLE customers (id INT PRIMARY KEY, name TEXT NOT NULL, tier INT);
CREATE TABLE orders (
  id INT PRIMARY KEY,
  customer INT NOT NULL REFERENCES customers(id) ON DELETE CASCADE,
  total DECIMAL(12, 2)
);
INSERT INTO customers (id, name, tier) VALUES (1, 'Acme', 1), (2, 'Beta', 2);
INSERT INTO orders (id, customer, total) VALUES (10, 1, 12.50), (11, 1, 7.25);

SELECT c.name, COUNT(o.id) AS orders, SUM(o.total) AS sales
FROM customers c
LEFT JOIN orders o ON o.customer = c.id
WHERE c.tier <= 2
GROUP BY c.name
ORDER BY sales DESC, c.name
LIMIT 10;
```

## What there is

| Statement | Notes |
|---|---|
| `SELECT [DISTINCT] * \| value [AS name], ... FROM table [alias]` | Also `table.*`, and `SELECT` without `FROM` |
| `WHERE`, `GROUP BY`, `HAVING`, `ORDER BY`, `LIMIT`, `OFFSET` | `ORDER BY` takes values, names given with `AS`, or positions, and `NULLS FIRST` or `LAST`. `FETCH FIRST n ROWS ONLY` works too |
| `[INNER]`, `LEFT`, `RIGHT` or `FULL [OUTER] JOIN ... ON condition` or `USING (field)` | Also `CROSS JOIN`, and tables separated by commas |
| `UNION`, `INTERSECT`, `EXCEPT`, each with `[ALL]` | `ORDER BY`, `LIMIT` and `OFFSET` come last, and are for the whole |
| `WITH [RECURSIVE] name AS (SELECT ...)` | See [below](#naming-a-part-of-a-query) |
| Queries in parentheses | As a value, as a table, and after `IN`, `EXISTS` or a comparison. See [below](#queries-within-queries) |
| Arithmetic, `CASE`, `CAST` and functions | See [Arithmetic](#arithmetic) and [Functions](#functions) |
| Window functions | See [below](#window-functions) |
| `INSERT INTO table (fields) VALUES (...), ...` or `SELECT ...` | The fields must be named |
| `UPDATE table SET field = value, ... WHERE condition` | Write `ALL` instead of `WHERE` to change every record |
| `DELETE FROM table WHERE condition` | The same |
| `CREATE TABLE [IF NOT EXISTS]` | With `PRIMARY KEY`, also [of several fields](#primary-keys-of-several-fields), `NOT NULL`, `UNIQUE`, `REFERENCES`, `FOREIGN KEY`, `DEFAULT` and `CHECK`. See [below](#defaults-and-checks) |
| `DROP TABLE [IF EXISTS]` | |
| `ALTER TABLE ... ADD`, `RENAME ... TO`, `DROP [COLUMN]` | |
| `CREATE [OR REPLACE] VIEW name AS SELECT ...`, `DROP VIEW [IF EXISTS] name` | See [below](#views) |
| `CREATE [OR REPLACE] TRIGGER`, `DROP TRIGGER [IF EXISTS] name` | See [below](#triggers) |
| `CREATE [UNIQUE] INDEX name ON table (fields)`, `DROP INDEX name ON table` | |
| `BEGIN`, `START TRANSACTION`, `COMMIT`, `ROLLBACK` | |
| `EXPLAIN [ANALYZE] SELECT ...` | |

Conditions can use `=`, `<>`, `!=`, `<`, `<=`, `>`, `>=`, `[NOT] LIKE`, `[NOT] IN (values)`,
`[NOT] BETWEEN`, `IS [NOT] NULL`, `AND`, `OR` and `NOT`. They compare a field or a
calculation with a value, another field or a calculation.

Types are `TEXT`, `INT`, `FLOAT`, `BOOL`, `TIMESTAMP`, `UUID` and `DECIMAL(digits, places)`.
Common other names for them work too, such as `INTEGER`, `BIGINT`, `VARCHAR`, `REAL`,
`DOUBLE PRECISION`, `BOOLEAN` and `NUMERIC(12, 2)`. All integers have 64 bits.

Following a reference with a dot, as in [AQL](aql.md#references), saves many joins:
`SELECT id, customer.name FROM orders`.

### Arithmetic

```sql
SELECT id, price * n AS total FROM lines WHERE price * n > 100 ORDER BY total DESC;
SELECT customer, SUM(price * n) / COUNT(*) AS typical FROM lines GROUP BY customer;
UPDATE stock SET n = n - 1 WHERE id = 7;
```

- `INT` and `DECIMAL` are exact. A result that does not fit is an error, never a wrong number.
- Dividing two `INT` drops the fraction, as in PostgreSQL and SQLite: `7 / 2` is 3. Dividing
  a `DECIMAL`, or anything with a `FLOAT`, gives a `FLOAT`.
- Dividing by zero, or calculating with a missing value, gives a missing value.
- `UPDATE` rounds a calculated number to the places of a `DECIMAL` field, halves away from
  zero. Every new value is worked out from what the record was before.
- Put spaces around a minus: `n - 1`. Names can contain hyphens, so `n-1` is a name.
- An index on a field is not used to find a calculation on it: write `n > 9` rather than
  `n + 1 > 10`.

### Functions

| For | Functions |
|---|---|
| Text | `LOWER`, `UPPER`, `LENGTH`, `TRIM`, `LTRIM`, `RTRIM`, `SUBSTRING`, `LEFT`, `RIGHT`, `REPLACE`, `STRPOS`, `CONCAT`, and `a \|\| b` |
| Numbers | `ABS`, `SIGN`, `ROUND`, `CEIL`, `FLOOR`, `MOD`, `POWER`, `SQRT` |
| Missing values | `COALESCE`, `NULLIF`, `GREATEST`, `LEAST` |
| Times | `NOW()`, `CURRENT_TIMESTAMP`, `CURRENT_DATE`, `DATE`, `DATE_TRUNC('month', t)`, `EXTRACT(YEAR FROM t)`, `t + INTERVAL '7 days'` |
| Totals | `COUNT`, `SUM`, `AVG`, `MIN`, `MAX`, `STRING_AGG(name, ', ')`, each with `DISTINCT` inside or `FILTER (WHERE ...)` after |

```sql
SELECT name, CASE WHEN tier = 1 THEN 'gold' ELSE 'plain' END AS level FROM customers;
SELECT COUNT(*) AS orders, COUNT(*) FILTER (WHERE total > 10) AS big FROM orders;
SELECT CAST(total AS INT) AS whole, UPPER(customer.name) AS buyer FROM orders;
```

An index on a field is not used to find a function of it.

### Queries within queries

```sql
SELECT name FROM customers WHERE id IN (SELECT customer FROM orders WHERE total > 10);
SELECT id FROM orders WHERE total > (SELECT AVG(total) FROM orders);
SELECT name FROM customers c WHERE NOT EXISTS (SELECT 1 FROM orders o WHERE o.customer = c.id);
SELECT name, (SELECT MAX(total) FROM orders o WHERE o.customer = c.id) AS best FROM customers c;
SELECT AVG(n) AS typical FROM (SELECT COUNT(*) AS n FROM orders GROUP BY customer) t;
```

A query that does not use the one around it is run once, first. One that does is run once for
each different set of values it uses. If no index helps it, it soon builds a table in memory
instead of reading everything again.

As a value, a query must return one field and at most one record. As in all of SQL, `NOT IN`
finds nothing if the inner query returns a missing value.

### Naming a part of a query

```sql
WITH sales AS (SELECT customer, SUM(total) AS total FROM orders GROUP BY customer)
SELECT c.name, s.total FROM customers c JOIN sales s ON s.customer = c.id ORDER BY s.total DESC;

WITH RECURSIVE days(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM days WHERE n < 7)
SELECT n FROM days;
```

### Window functions

`ROW_NUMBER`, `RANK`, `DENSE_RANK`, `NTILE`, `LAG`, `LEAD`, `FIRST_VALUE`, `LAST_VALUE` and all
the totals can be followed by `OVER ([PARTITION BY ...] [ORDER BY ...] [ROWS BETWEEN ... AND ...])`:

```sql
SELECT id, total, SUM(total) OVER (PARTITION BY customer ORDER BY id) AS so_far,
  RANK() OVER (ORDER BY total DESC) AS place
FROM orders;
```

### Views

A view is a query with a name. It is run each time it is read, so it is always up to date, and
it cannot be written to. `INSPECT VIEWS` lists them. An agent needs permission for what a view
reads.

```sql
CREATE VIEW spent AS
  SELECT c.id, c.name, COALESCE(SUM(o.total), 0) AS total
  FROM customers c LEFT JOIN orders o ON o.customer = c.id GROUP BY c.id, c.name;
SELECT name FROM spent WHERE total > 10;
```

### Defaults and checks

```sql
CREATE TABLE stock (
  id INT PRIMARY KEY,
  n INT NOT NULL DEFAULT 0 CHECK (n >= 0),
  low INT,
  added TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
  CHECK (low IS NULL OR low <= n + 100)
);
```

A default is used when an `INSERT` leaves out the field, not when it gives `NULL`. A check
refuses a record for which it is false; as in all of SQL, a missing value passes. A check can use
only the record itself. It is made with the table, and cannot be added later.

### Primary keys of several fields

```sql
CREATE TABLE sale_items (sale INT, item TEXT, n INT, PRIMARY KEY (sale, item));
INSERT INTO sale_items (sale, item, n) VALUES (1, 'pen', 5), (1, 'ink', 2);
SELECT item, n FROM sale_items WHERE sale = 1;
```

Records are kept in the order of the key, so a query that fixes its first fields, as above, needs
no other index. Put the field that is searched for by itself first.

In AQL, such a record is written with all of its key: `DERIVED FROM sale_items(1, "pen")`. Another
table cannot refer to one with `REFERENCES`, since a reference holds one value.

### Triggers

A trigger runs for each record that a statement adds, changes or removes, in the same
transaction. If it fails, the statement is undone.

```sql
CREATE TABLE goods (item TEXT PRIMARY KEY, n INT NOT NULL);
CREATE TABLE sold (id INT PRIMARY KEY, item TEXT, n INT, note TEXT);

CREATE TRIGGER check_sale BEFORE INSERT ON sold BEGIN
  SET NEW.note = TRIM(NEW.note);
  SELECT RAISE(ABORT, 'not enough ' || NEW.item) FROM goods WHERE item = NEW.item AND n < NEW.n;
END;

CREATE TRIGGER take AFTER INSERT ON sold WHEN (NEW.n > 0) BEGIN
  UPDATE goods SET n = n - NEW.n WHERE item = NEW.item;
END;
```

```
CREATE [OR REPLACE] TRIGGER name BEFORE | AFTER
  INSERT | UPDATE [OF field, ...] | DELETE [OR ...]
  ON table [FOR EACH ROW] [WHEN (condition)]
BEGIN statement; ... END
```

- `NEW` is the record as it will be, and `OLD` as it was. `NEW.field` and `OLD.field` can stand
  wherever a value can.
- `BEFORE` can change the record with `SET NEW.field = value`, or refuse it with
  `SELECT RAISE(ABORT, 'why')`. It cannot write anything else.
- `AFTER` runs once the whole statement is done and checked. It can use `INSERT`, `UPDATE`,
  `DELETE` and `SELECT`, also with `RAISE`.
- `UPDATE OF field` runs only if the value of the field really changes.
- Records removed or cleared because of a reference set off triggers too.
- Triggers can set off others, up to 32 in a row. More is an error.
- What a trigger does needs no permission of the agent who set it off. Only an agent that may
  do everything can make one.
- On a [branch](aql.md#branches), triggers change the branch. `MERGE` runs none: what they did is
  merged with the rest.
- A change that would break a trigger, such as dropping a field it uses, is refused.
- Triggers cannot read `knowledge`, `relations`, `tasks` or `events`, nor write them.

`INSPECT TRIGGERS` lists them.

### Records together with knowledge

These can be read like tables, in any query, unless you have a table or view of the same name:

| Name | Fields |
|---|---|
| `knowledge` | `id`, `subject`, `attribute`, `value`, `kind`, `confidence`, `state`, `source`, `agent`, `note`, `at` |
| `relations` | `source`, `relation`, `target`, `weight` |
| `tasks` | `task`, `title`, `agent`, `state`, `attempts`, `priority`, `start`, `due`, `checkpoint`, `result`, `changed` |
| `events` | What happened to tasks: `task`, `at`, `agent`, `event`, `text` |

`RECALL` and `TRACE` can stand in parentheses after `FROM` or `JOIN`, with all that they can do.
So one query can combine records, evidence, meaning and relations:

```sql
SELECT c.name, k.value AS growth, SUM(o.total) AS spent
FROM customers c
JOIN knowledge k ON k.subject = c.name AND k.attribute = 'growth'
JOIN orders o ON o.customer = c.id
WHERE k.confidence > 0.5
GROUP BY c.name, k.value;

SELECT c.name, k.attribute, k.value
FROM (RECALL * MATCHING "expansion" LIMIT 20) k JOIN customers c ON c.name = k.subject;

SELECT c.name, t.depth
FROM (TRACE FROM Acme VIA supplies DEPTH 3) t JOIN customers c ON c.name = t.entity;
```

`knowledge` has what plain `RECALL *` returns on the present branch: claims that hold now. All of
it is read before it is joined, so with many claims, `(RECALL subject)` or a `LIMIT` is faster.

## What differs from other databases

- **Text can be in single or double quotes.** So `WHERE name = "Acme"` compares with text.
  To compare with a field whose name needs quotes, write its table first: `c."full name"`.
- **Names are case-sensitive.** Keywords are not.
- `UPDATE` and `DELETE` without `WHERE` are refused, so that a forgotten condition cannot
  change everything.
- `LIKE` ignores case. `%` stands for any text and `_` for one character.
- Missing values sort before others, and after them with `DESC`.
- Without `ORDER BY`, results come in the order of the primary keys, first table first.
  With it, ties do. So the same query always gives the same order.
- Every table has a primary key of one field.
- `VARCHAR(20)` is refused, because the length would not be enforced.

## What there is not

- Stored procedures, and triggers that run once for a statement or call a function.
- References to a primary key of several fields.
- `NATURAL` and `LATERAL` joins, `RANGE` and `GROUPS` in windows, `GROUPING SETS`,
  `INSERT ... ON CONFLICT`, `RETURNING`, and `LIKE ... ESCAPE`.
- Checks or defaults added to a table that exists, except the default of a new field.

These are errors, never ignored. Programs that speak the PostgreSQL or MySQL protocol cannot
connect.

Simple queries, joins and totals use little memory. What goes beyond them holds its steps in
memory, and is stopped if one has more than 5,000,000 rows. That covers `RIGHT` and `FULL`
joins, functions, `CASE`, `WITH`, window functions, views, and queries that depend on the one
around them.

The tests run 61 queries of these kinds on several sets of data, and compare the results with
those of SQLite 3.54.1.
