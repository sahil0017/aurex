# Protect your data

Start a database, if you have not yet:

```sh
docker run -d --name mydb --restart unless-stopped -v mydb:/data sahil0012/aurex
```

Open a shell with `docker exec -it mydb aurex-cli -db /data`.

AUREX refuses changes that break the rules of your schema:

```sql
CREATE COLLECTION teams WITH SCHEMA { id: INT PRIMARY KEY, name: TEXT NOT NULL };
CREATE COLLECTION people WITH SCHEMA {
  id: INT PRIMARY KEY, email: TEXT NOT NULL,
  team: INT REFERENCES teams ON REMOVE SET NULL };
CREATE UNIQUE INDEX by_email ON people (email);
INSERT INTO teams { id: 1, name: "Red" };
INSERT INTO people { id: 1, email: "ann@example.com", team: 1 };
```

| Try | What happens |
|---|---|
| `INSERT INTO people { id: 1, email: "bo@example.com" }` | Refused: a record with id = 1 already exists |
| `INSERT INTO people { id: 2, email: "ann@example.com" }` | Refused: people(1) and people(2) have the same email = "ann@example.com", which must be unique |
| `INSERT INTO people { id: 2 }` | Refused: field email needs a value |
| `INSERT INTO people { id: 2, email: 5 }` | Refused: field email is TEXT and cannot hold 5 |
| `INSERT INTO people { id: 2, email: "bo@example.com", team: 9 }` | Refused: people(2) has team = 9, but teams(9) does not exist |
| `UPDATE people SET team = 1` | Refused: line 1, column 27: expected WHERE, or ALL to affect every record, found the end |
| `REMOVE FROM teams WHERE id = 1` | removed 1 record<br>note: cleared the reference in 1 record |

For references, `REFUSE` is the default and `CASCADE` removes the records that refer to it.
Group changes that belong together between `BEGIN;` and `COMMIT;`. An error undoes all of them,
and `ROLLBACK;` does so by choice.

`UPDATE` and `REMOVE` need a `WHERE`, or `ALL` if you mean everything. Put `EXPLAIN` in front to
see what they would do without doing it. To keep a copy of everything, see
[Backups](../connecting.md#in-docker).
