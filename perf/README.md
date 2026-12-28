# AUREXDB Performance & Benchmark Suite (`perf/`)

Centralized performance benchmarks, profiling scripts, and head-to-head comparisons for **AUREXDB**.

## Contents

| File / Directory | What It Benchmarks |
| --- | --- |
| `storage_bench_test.go` | Core engine (`Get`, `GetParallel`, `DurableCommit`, `BatchCommitParallel`, `BulkPut`) and B+ Tree `NextLeaf` `ScanRange`. |
| `indexes_bench_test.go` | Bloom filter (`MayContain`), 64-way Sharded Hash (`GetParallel`), and Bidirectional Graph (`Neighbors`, `ShortestPath`). |
| `epax_bench_test.go` | Head-to-head **Epistemic PAX vs. Row-Oriented JSON** on 50k cognitive claims (`RECALL` + in-place metadata updates). |
| `aql_bench_test.go` | End-to-end `aurex.DB` AQL execution (`FIND`, `RECALL`, `TRACE`, `PATH`). |
| `core/engine/big_bench_test.go` | One transaction that updates 500,000 records, with the most memory in use. |
| `internal/simd` | Comparing vectors with and without SIMD. |
| `sqlite/` | Head-to-head **AUREX vs. SQLite** comparison (`go run ./perf/sqlite`). |
| `run.sh` | Convenience runner for suites and CPU/memory profiling. |

## Quick Commands

```bash
# Run all Go micro- and macro-benchmarks
./perf/run.sh

# Run a specific suite
./perf/run.sh storage
./perf/run.sh indexes
./perf/run.sh epax
./perf/run.sh aql

# Run AUREX vs SQLite comparison (requires python3)
./perf/run.sh sqlite

# Capture CPU + heap profiles into perf/profiles/
./perf/run.sh profile
```
