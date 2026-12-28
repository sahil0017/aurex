package aql

// Summary is the short reference shown by HELP and given to agents over MCP.
const Summary = `AQL statements end with ; and keywords are case-insensitive. Text goes in quotes.
Names with spaces or symbols also need quotes: "Acme Corp".revenue

KNOWLEDGE (claims have ids such as k12)
  REMEMBER subject.attribute = value [clauses]     one value; differing claims conflict
  REMEMBER subject.attribute HAS value [clauses]   one of many values; never conflicts
    clauses: AS FACT|OBSERVATION|HYPOTHESIS|INFERENCE   CONFIDENCE 0..1   SOURCE "s"
             EVIDENCE "e", ...   DERIVED FROM k1, customers(42), ...   NOTE "n"
             VALID FROM "2026-01-01"   VALID UNTIL "2027-01-01"   EMBEDDING [0.1, -0.2, ...]
    a FACT needs EVIDENCE; an INFERENCE needs DERIVED FROM
    customers(42) is a record by primary key; the claim becomes stale if it changes
  RECALL subject | subject.attribute | *  [MATCHING "words"] [NEAR "text" | NEAR [0.1, -0.2, ...] | NEAR k12]
    [WHERE condition] [REQUIRE EVIDENCE] [INCLUDE STALE | INCLUDE ALL] [VALID AT "time"]
    [AS OF "time" | AS OF k12] [BUDGET n TOKENS] [LIMIT n]
    NEAR ranks by likeness of embeddings, best 10 unless LIMIT or BUDGET is given
    NEAR ... APPROXIMATE is quicker with very many embeddings, but may miss some
    condition fields: id subject attribute value kind confidence source agent state note
  REVISE k1 [TO value] [clauses] [BECAUSE "why"]   claims resting on k1 become stale
  VALIDATE k3                                      k3 still follows from its premises as they are now
  EMBED [AGAIN] WITH "model" [AT "http://..."] | NONE
                                                   get embeddings from an Ollama model, for NEAR "text"
  EMBED k1 AS [0.1, ...]                           give a claim an embedding, from your own model
  CONFIRM k1 [BECAUSE "why"]                       it proved right; raises trust in its source
  INVALIDATE k1 [AS WRONG] [BECAUSE "why"]         withdraw; AS WRONG lowers trust in its source
  DECIDE "what" BECAUSE k1, k2 [NOTE "n"]          record a decision and its basis
  WHY k3 [AS OF ...]     what it rests on          IMPACT k1 | customers(42)   what rests on it
  HISTORY k1             every version             RECONCILE subject.attribute [PREFER k2 [BECAUSE "why"]]

BRANCHES
  BRANCH name [FROM parent]     create and switch  USE BRANCH name
  INSPECT MERGE name            preview            MERGE name [PREFER BRANCH | PREFER TARGET]
  DISCARD BRANCH name

AGENTS AND TASKS (tasks have ids such as t7)
  REGISTER AGENT name [SANDBOXED]                  USE AGENT name
  CREATE TOKEN FOR agent        lets it log in over the network; shown once
  CREATE TOKEN TO COPY          lets another computer keep a copy: aurex-cli -db ADDRESS follow FOLDER
  CREATE TOKEN TO HOST TENANTS  lets another database keep tenants in this one
  REVOKE TOKENS FOR agent       logs it out everywhere
  LIMIT AGENT name TO 600 STATEMENTS PER MINUTE, 5 SECONDS, 100 MB | LIMIT AGENT name NONE
  REVOKE ALL FROM agent         it may then do only what is granted; GRANT ALL TO agent undoes that
  GRANT | REVOKE READ, WRITE ON customers, KNOWLEDGE, RELATIONS TO | FROM agent
  A tenant is a database within the database, with its own agents, knowledge and records:
  CREATE TENANT acme            DROP TENANT acme   USE TENANT acme | NONE
  LIMIT TENANT acme TO 6000 STATEMENTS PER MINUTE, 30 SECONDS, 2 GB | LIMIT TENANT acme NONE
  A shard is another database, with its own server, that holds tenants of this one:
  ADD SHARD eu AT "address"     CREATE TENANT acme ON eu    DROP SHARD eu    INSPECT SHARDS
  ASSIGN TASK "title" TO agent | ANYONE [PRIORITY 0..1000] [AFTER t1, t2] [START AT "time"] [DUE "time"]
    [LEASE 5 MINUTES] [RETRIES n] [EVERY 1 DAY]
  NEXT TASK                     take the most urgent one that is ready, with its last checkpoint
  RESUME t7                     take a certain one
  CHECKPOINT t7 STATE "any text"                   COMPLETE t7 [RESULT "text"]
  FAIL TASK t7 [BECAUSE "why"]  try again later    RELEASE TASK t7   leave the rest to another
  ALTER TASK t7 [TO agent | ANYONE] [PRIORITY ...] CANCEL TASK t7 [BECAUSE "why"]
  RETRY TASK t7                 after it was given up                HISTORY t7   what happened to it
  Before doing something outside that must not happen twice, such as sending an email:
  START ACTION "email invoice 7" FOR t7 [AGAIN]    do it only if this returns perform = true
  FINISH ACTION "email invoice 7" FOR t7 [RESULT "text"]
  FAIL ACTION "email invoice 7" FOR t7 [BECAUSE "why"]   it surely did not happen

RECORDS
  CREATE COLLECTION c WITH SCHEMA { id: INT PRIMARY KEY, name: TEXT NOT NULL, ... }
    types: TEXT INT FLOAT BOOL TIMESTAMP UUID, and DECIMAL(12, 2) for money: 12 digits, 2 after
    the point, exact; returned as text              DROP COLLECTION c
    refer to another collection's primary key with
      customer: INT REFERENCES customers [ON REMOVE REFUSE | CASCADE | SET NULL]
    and reach its fields in FIND, WHERE and ORDER BY as customer.name
  ALTER COLLECTION c ADD FIELD f: TYPE [NOT NULL] [REFERENCES ...] [FILL value]
    FILL gives existing records a value            ALTER COLLECTION c DROP FIELD f
  ALTER COLLECTION c RENAME FIELD f TO g
  CREATE [UNIQUE] INDEX i ON c (field, ...)        DROP INDEX i ON c
  INSERT INTO c { id: 1, name: "x" }, { ... }
  FIND RECORDS | field [AS name], ... IN c [WHERE condition] [ORDER BY field [DESC], ...] [LIMIT n] [OFFSET m]
  FIND c.name, o.id IN customers AS c [LEFT] JOIN orders AS o ON o.customer = c.id ...
    LEFT keeps records without a match; fields can be compared with fields
  FIND customer.name, COUNT(*), SUM(total) AS sales IN orders [WHERE condition]
    [GROUP BY customer.name, ...] [HAVING sales > 100] [ORDER BY sales DESC] ...
    totals: COUNT(*) COUNT(field) COUNT(DISTINCT field) SUM AVG MIN MAX; they ignore missing values
  UPDATE c SET field = value, ... WHERE condition | ALL
  REMOVE FROM c WHERE condition | ALL
  EXPLAIN FIND | RECALL | TRACE | PATH | UPDATE | REMOVE ...   how it would run, and useful indexes
  EXPLAIN ANALYZE FIND | RECALL | TRACE | PATH ... run it and show counts and times

SQL works too, for records: SELECT with JOIN (LEFT, RIGHT, FULL), GROUP BY, HAVING, ORDER BY, LIMIT,
  UNION, INTERSECT, EXCEPT, WITH [RECURSIVE], subqueries, EXISTS, CASE, CAST, window functions, and
  LOWER UPPER LENGTH TRIM SUBSTRING REPLACE CONCAT ABS ROUND CEIL FLOOR COALESCE NULLIF GREATEST LEAST
  NOW DATE DATE_TRUNC EXTRACT STRING_AGG; INSERT INTO t (a, b) VALUES (1, 'x') | SELECT ...; UPDATE;
  DELETE FROM; CREATE | ALTER | DROP TABLE, with DEFAULT and CHECK; CREATE | DROP VIEW;
  PRIMARY KEY (a, b) after the fields for a key of several;
  CREATE TRIGGER x BEFORE | AFTER INSERT | UPDATE [OF f] | DELETE ON t [WHEN (NEW.n > 1)] BEGIN ...; END,
    where BEFORE can SET NEW.f = value or SELECT RAISE(ABORT, 'why'), and AFTER can write records
  One query can also read knowledge, relations, tasks and events as tables, and RECALL or TRACE:
    SELECT c.name, k.value FROM customers c JOIN knowledge k ON k.subject = c.name WHERE k.confidence > 0.5
    SELECT k.id, c.id FROM (RECALL * NEAR "growth" LIMIT 9) k JOIN customers c ON c.name = k.subject
  FIND, UPDATE and SQL take + - * / % with spaces around them: SUM(price * n), SET n = n - 1

GRAPH
  CONNECT src TO dst AS relation [WEIGHT w] [WITH { k: "v", ... }]
  DISCONNECT src FROM dst AS relation
  TRACE FROM entity [VIA rel, ...] [OUTGOING | INCOMING | BOTH] [DEPTH n] [MIN WEIGHT w] [LIMIT n]
  PATH FROM src TO dst [VIA rel, ...]              shortest path (bidirectional BFS)

CONDITIONS   = != < <= > >=   CONTAINS | STARTS WITH | ENDS WITH "text"
             LIKE "a%"   [NOT] IN (v1, v2)   BETWEEN a AND b   IS [NOT] NULL   AND OR NOT ( )

PARAMETERS
  $1 or $name stands for quoted text, a number, TRUE, FALSE, NULL or an embedding, with its
  value given beside the statement. The value is never read as AQL.

OTHER
  BEGIN; ... COMMIT; or ROLLBACK;                  all or nothing; any error rolls back
  BEGIN CONCURRENT; ... COMMIT;                    without making others wait; COMMIT may ask to run it again
  BACKUP TO "folder"                               a copy of the database, made while it is used
  PRUNE HISTORY BEFORE "2026-01-01"                give up replaced versions of claims from before
  INSPECT AGENTS | BRANCHES | TASKS | ACTIONS [FOR t7] | CONFLICTS | DECISIONS | SOURCES | COLLECTIONS | VIEWS | TRIGGERS | GRAPH | ENTITIES | ROUTER | MODEL | DATABASE | TENANTS | SHARDS
  INSPECT COPIES                                   who follows this database, and how far behind they are
  INSPECT ADVICE                                   indexes that would have helped what has run
  HELP`
