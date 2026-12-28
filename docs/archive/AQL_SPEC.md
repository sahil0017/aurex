# AQL — Autonomous Query Language Specification (Draft v0.1)

> **Archived, and not how AUREX works.** This is an early proposal, and much of it is not built or
> was built differently. See the [AQL reference](../aql.md) and [SQL](../sql.md) for what works.

**AQL** is AUREX's native query language unifying relational, graph, vector, cognitive, branching, transaction, distribution, and security operations under a single grammar.

AUREX also provides a **SQL compatibility layer** (documented subset of ANSI SQL / PostgreSQL wire protocol) that compiles to the same logical query plan for conventional applications.

---

## 1. Design Principles

1. **Multi-model composability:** A single query can combine structured filters, graph traversals, vector similarity, and cognitive evidence requirements.
2. **Explicit epistemic & consistency semantics:** Evidence requirements, temporal validity, budgets, and consistency modes are first-class syntax, never hidden flags.
3. **Deterministic parsing:** LL(k) / Pratt-friendly grammar with unambiguous keywords and block delimiters.
4. **Familiarity for SQL engineers:** Standard expressions, predicates (`WHERE`, `AND`, `OR`, `IN`, `BETWEEN`), ordering, limits, and transaction blocks.

---

## 2. Command Families Overview

| Category | Statements |
| --- | --- |
| **DDL** | `CREATE COLLECTION`, `ALTER COLLECTION`, `DROP COLLECTION`, `CREATE INDEX`, `DROP INDEX` |
| **CRUD** | `INSERT INTO`, `FIND RECORDS IN`, `UPDATE`, `REMOVE FROM` |
| **Knowledge** | `REMEMBER`, `RECALL`, `REVISE`, `INVALIDATE` |
| **Graph** | `CONNECT`, `TRACE`, `DISCONNECT` |
| **Agent** | `ASSIGN`, `EXECUTE`, `CHECKPOINT`, `RESUME` |
| **Intelligence** | `REASON`, `VALIDATE`, `RECONCILE` |
| **Branching** | `BRANCH`, `EXPLORE`, `MERGE` |
| **Transactions** | `BEGIN`, `COMMIT`, `ROLLBACK` |
| **Distribution** | `PARTITION`, `DISTRIBUTE`, `REPLICATE`, `REBALANCE`, `INSPECT SHARDS`, `ANALYZE PARTITIONS` |
| **Security** | `GRANT`, `REVOKE`, `POLICY` |

---

## 3. Core Lexical Rules

- **Keywords:** Case-insensitive (`FIND`, `find`, `Find` are equivalent; uppercase preferred in docs).
- **Identifiers:** `[a-zA-Z_][a-zA-Z0-9_]*` or double-quoted `"identifier"`.
- **Strings:** Single-quoted `'text'` (standard SQL escaping `''`) or double-quoted strings in JSON/map option blocks.
- **Numbers:** 64-bit signed integers, 64-bit floats, and exact `DECIMAL` literals.
- **Booleans / Null:** `TRUE`, `FALSE`, `NULL`.
- **Comments:** `-- single line` and `/* multi-line */`.
- **Statement terminator:** `;`.

---

## 4. Formal Grammar (Core Subset EBNF)

```ebnf
program        = { statement ";" } ;

statement      = ddl_stmt
               | crud_stmt
               | knowledge_stmt
               | graph_stmt
               | agent_stmt
               | intelligence_stmt
               | branch_stmt
               | txn_stmt
               | dist_stmt
               | security_stmt ;

/* --- DDL --- */
ddl_stmt       = create_coll | alter_coll | drop_coll | create_index | drop_index ;

create_coll    = "CREATE" "COLLECTION" ident "WITH" "SCHEMA" "{" field_def { "," field_def } "}" ;
field_def      = ident data_type { constraint } ;
data_type      = "UUID" | "INT" | "BIGINT" | "FLOAT" | "DECIMAL" | "STRING" | "TEXT"
               | "BOOL" | "TIMESTAMP" | "BYTES" | "JSON"
               | "VECTOR" "(" int_lit ")" ;
constraint     = "PRIMARY" "KEY" | "NOT" "NULL" | "UNIQUE" | "DEFAULT" expr ;

create_index   = "CREATE" [ "UNIQUE" ] "INDEX" ident "ON" ident "(" ident { "," ident } ")"
                 [ "USING" ( "BTREE" | "LSM" | "HASH" | "HNSW" ) ] ;

/* --- CRUD --- */
crud_stmt      = insert_stmt | find_stmt | update_stmt | remove_stmt ;

insert_stmt    = "INSERT" "INTO" ident object_lit ;
find_stmt      = "FIND" [ "RECORDS" ] [ select_list ] "IN" ident
                 [ "WHERE" expr ]
                 [ "ORDER" "BY" order_item { "," order_item } ]
                 [ "LIMIT" int_lit ]
                 [ "OFFSET" int_lit ] ;
update_stmt    = "UPDATE" ident "SET" assign { "," assign } [ "WHERE" expr ] ;
remove_stmt    = "REMOVE" "FROM" ident [ "WHERE" expr ] ;

/* --- Knowledge --- */
knowledge_stmt = remember_stmt | recall_stmt | revise_stmt | invalidate_stmt ;

remember_stmt  = "REMEMBER" ( "FACT" | "OBSERVATION" | "HYPOTHESIS" | "INFERENCE" )
                 "ABOUT" expr
                 "ASSERT" string_lit
                 [ "WITH" object_lit ] ;

recall_stmt    = "RECALL" [ "FROM" ( "ALL" "SHARDS" | ident ) ]
                 [ "FOR" "TASK" string_lit ]
                 [ "WHERE" expr ]
                 [ "USING" object_lit ]
                 [ "WITH" "BUDGET" object_lit ]
                 [ "LIMIT" int_lit ] ;

revise_stmt    = "REVISE" "KNOWLEDGE" expr "SET" object_lit [ "REASON" string_lit ] ;
invalidate_stmt = "INVALIDATE" "KNOWLEDGE" expr [ "REASON" string_lit ] ;

/* --- Graph --- */
graph_stmt     = connect_stmt | trace_stmt | disconnect_stmt ;

connect_stmt   = "CONNECT" expr "TO" expr "AS" ident [ "WITH" object_lit ] ;
trace_stmt     = "TRACE" "FROM" expr [ "VIA" ident ] [ "DEPTH" int_lit ] [ "WHERE" expr ] ;
disconnect_stmt = "DISCONNECT" expr "FROM" expr [ "AS" ident ] ;

/* --- Branching --- */
branch_stmt    = "BRANCH" "CREATE" ident [ "FROM" ident ]
               | "EXPLORE" ident "{" { statement ";" } "}"
               | "MERGE" ident "INTO" ident [ "STRATEGY" string_lit ] ;

/* --- Transactions --- */
txn_stmt       = "BEGIN" [ "TRANSACTION" ] [ "ISOLATION" ( "SNAPSHOT" | "SERIALIZABLE" ) ]
                 [ "MODE" ( "ACID" | "SAGA" ) ]
               | "COMMIT"
               | "ROLLBACK" ;

/* --- Distribution --- */
dist_stmt      = "PARTITION" ident "BY" partition_spec
               | "DISTRIBUTE" ident "ACROSS" "CLUSTER" ident "BY" shard_spec
               | "REPLICATE" ident "WITH" object_lit
               | "INSPECT" "SHARDS" "OF" ident
               | "ANALYZE" "PARTITIONS" ident
               | "REBALANCE" ident "USING" "STRATEGY" string_lit ;

/* --- Security --- */
security_stmt  = "GRANT" ident { "," ident } "ON" ident "TO" ident
               | "REVOKE" ident { "," ident } "ON" ident "FROM" ident
               | "POLICY" ident "ON" ident "FOR" ident "USING" "(" expr ")" ;
```

---

## 5. Canonical Examples

### 5.1 Relational DDL + CRUD
```sql
CREATE COLLECTION customers WITH SCHEMA {
  id: UUID PRIMARY KEY,
  tenant_id: UUID NOT NULL,
  name: STRING NOT NULL,
  city: STRING,
  embedding: VECTOR(1536),
  created_at: TIMESTAMP
};

INSERT INTO customers {
  id: '550e8400-e29b-41d4-a716-446655440000',
  tenant_id: '11111111-1111-1111-1111-111111111111',
  name: 'Acme Corp',
  city: 'Bangalore'
};

FIND RECORDS IN customers WHERE city = 'Bangalore' ORDER BY created_at DESC LIMIT 20;
```

### 5.2 Cognitive Memory & Hybrid Recall
```sql
REMEMBER OBSERVATION ABOUT entity('acme-corp')
ASSERT 'Q3 revenue grew 24% YoY'
WITH {
  source: 'sec-10q-2026-q3',
  confidence: 0.96,
  valid_from: '2026-10-01T00:00:00Z',
  evidence: ['doc:sec-10q-p14']
};

RECALL FROM ALL SHARDS
FOR TASK "Company expansion research"
USING {
  semantic: TRUE,
  graph: TRUE,
  temporal: TRUE,
  evidence: REQUIRED
}
WITH BUDGET {
  max_tokens: 10000,
  max_latency_ms: 1500
};
```

### 5.3 Agent Branching & Validation
```sql
BRANCH CREATE research_01 FROM main;
-- execute exploratory writes on branch research_01
VALIDATE BRANCH research_01;
MERGE research_01 INTO main STRATEGY "EVIDENCE_PRIORITY";
```

### 5.4 Distribution & Sharding
```sql
PARTITION orders BY RANGE(created_at) INTERVAL MONTHLY;
DISTRIBUTE orders ACROSS CLUSTER aurex_cluster BY HASH(tenant_id, customer_id);
REPLICATE orders WITH { factor: 3, consistency: "QUORUM" };
INSPECT SHARDS OF orders;
ANALYZE PARTITIONS orders;
REBALANCE orders USING STRATEGY "WORKLOAD_AWARE";
```

---

## 6. SQL Compatibility Boundary (v1)

To ensure conventional applications run without rewriting queries to AQL, the SQL frontend (`query/sql`) compiles the following documented subset into AUREX's unified logical plan:

- **DDL:** `CREATE TABLE`, `ALTER TABLE`, `DROP TABLE`, `CREATE INDEX`, `DROP INDEX`.
- **DML:** `SELECT` (projections, `WHERE`, `JOIN`, `GROUP BY`, `HAVING`, `ORDER BY`, `LIMIT`/`OFFSET`, aggregates `COUNT/SUM/AVG/MIN/MAX`), `INSERT`, `UPDATE`, `DELETE`.
- **Transactions:** `BEGIN`, `COMMIT`, `ROLLBACK`, `SAVEPOINT`.
- **Wire Compatibility:** PostgreSQL v3 wire protocol subset for standard Go (`pgx`/`database/sql`), Python (`psycopg`), and CLI (`psql`) clients.
