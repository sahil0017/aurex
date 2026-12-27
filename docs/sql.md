# SQL

AUREX understands part of SQL. The statements below can be used anywhere AQL can: in the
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
| `SELECT [DISTINCT] * \| field [AS name], ... FROM table [alias]` | Also `table.*`, and the totals `COUNT`, `SUM`, `AVG`, `MIN`, `MAX` and `COUNT(DISTINCT field)` |
| Arithmetic: `+`, `-`, `*`, `/`, `%` and parentheses | Wherever a field can stand, in totals too: `SUM(price * n)`. See [below](#arithmetic) |
| Queries in parentheses | After a comparison, `IN` or `NOT IN`. See [below](#queries-within-queries) |
| `UNION [ALL]` | Between any number of queries. `ORDER BY`, `LIMIT` and `OFFSET` come last, and are for the whole |
| `[INNER] JOIN`, `LEFT [OUTER] JOIN ... ON condition` | Up to 15, on any condition |
| `WHERE`, `GROUP BY`, `HAVING`, `ORDER BY`, `LIMIT`, `OFFSET` | `ORDER BY` takes several fields, names given with `AS`, or positions |
| `INSERT INTO table (fields) VALUES (...), ...` | The fields must be named |
| `UPDATE table SET field = value, ... WHERE condition` | The value can be another field or a calculation, as in `SET n = n - 1`. Write `ALL` instead of `WHERE` to change every record |
| `DELETE FROM table WHERE condition` | The same |
| `CREATE TABLE [IF NOT EXISTS]` | With `PRIMARY KEY`, `NOT NULL`, `UNIQUE`, `REFERENCES` and `FOREIGN KEY` |
| `DROP TABLE [IF EXISTS]` | |
| `ALTER TABLE ... ADD`, `RENAME ... TO`, `DROP [COLUMN]` | |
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

### Queries within queries

```sql
SELECT name FROM customers WHERE id IN (SELECT customer FROM orders WHERE total > 100);
SELECT id FROM orders WHERE total > (SELECT AVG(total) FROM orders);
DELETE FROM orders WHERE customer NOT IN (SELECT id FROM customers WHERE tier = 1);
```

The inner query is run once, first. So it cannot use fields of the query around it; use a
`JOIN` for that. It must return one field, and after a comparison at most one value. As in all
of SQL, `NOT IN` finds nothing if the inner query returns a missing value.

## What differs from other databases

- **Text can be in single or double quotes.** So `WHERE name = "Acme"` compares with text.
  To compare with a field whose name needs quotes, write its table first: `c."full name"`.
- **Names are case-sensitive.** Keywords are not.
- `UPDATE` and `DELETE` without `WHERE` are refused, so that a forgotten condition cannot
  change everything.
- `LIKE` ignores case. `%` stands for any text and `_` for one character. There is no `ESCAPE`.
- Missing values sort before others, and after them with `DESC`.
- Without `ORDER BY`, results come in the order of the primary keys, first table first.
  With it, ties do. So the same query always gives the same order.
- Every table has a primary key of one field.
- `VARCHAR(20)` is refused, because the length would not be enforced.

## What there is not

`EXISTS`, queries that depend on the one around them, queries after `FROM` or `SELECT`,
`INTERSECT`, `EXCEPT`, functions other than the totals, `CASE`, window functions, `WITH`, views, `RIGHT` and `FULL JOIN`, `USING`, `DEFAULT`, `CHECK`, triggers and `INSERT ...
SELECT`. These are errors, never ignored. Programs that speak the PostgreSQL or MySQL
protocol cannot connect.
