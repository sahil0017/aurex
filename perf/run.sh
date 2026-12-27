#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

MODE="${1:-all}"

case "$MODE" in
  all)
    go test ./perf -run '^$' -bench . -benchmem -benchtime 1s
    ;;
  storage)
    go test ./perf -run '^$' -bench 'Benchmark(Engine|BTree)' -benchmem -benchtime 1s
    ;;
  indexes)
    go test ./perf -run '^$' -bench 'Benchmark(Bloom|Hash|LSM|HNSW|Graph)' -benchmem -benchtime 1s
    ;;
  epax)
    go test ./perf -run '^$' -bench 'Benchmark(Recall50k|UpdateEpistemic)' -benchmem -benchtime 1s
    ;;
  aql)
    go test ./perf -run '^$' -bench 'BenchmarkAQL' -benchmem -benchtime 1s
    ;;
  sqlite)
    go run ./perf/sqlite
    ;;
  profile)
    mkdir -p perf/profiles
    go test ./perf -run '^$' -bench 'Benchmark(EngineGet|Recall50k_EpistemicPAX|HNSWSearch)' \
      -benchmem -benchtime 2s \
      -cpuprofile perf/profiles/cpu.prof \
      -memprofile perf/profiles/mem.prof
    echo "Profiles written to perf/profiles/cpu.prof and perf/profiles/mem.prof"
    echo "Inspect with: go tool pprof -http=:8080 perf/profiles/cpu.prof"
    ;;
  *)
    echo "Usage: $0 [all|storage|indexes|epax|aql|sqlite|profile]"
    exit 2
    ;;
esac
