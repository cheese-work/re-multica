#!/usr/bin/env bash
# Simulated read-path benchmark on 10 and 1,000 synthetic issues.
#
#   DATABASE_URL=postgres://user:pass@localhost:5432/db scripts/perf/regression-guard.sh [report-dir]
#   DATABASE_URL=... scripts/perf/regression-guard.sh --inject
#
# Needs a disposable local PostgreSQL 17 (the URL must point at localhost) and
# installed pnpm dependencies. It migrates the database, runs the backend guard
# (statement counts per read must not grow with the workspace) and the board
# render guard (mounted cards and commits must not grow with issues), and
# writes report.json, board-report.json and timing.json to report-dir.
#
# --inject applies scripts/perf/inject-*.patch, expects both guards to fail,
# and restores the files. It refuses to run when those files have local edits.
set -euo pipefail

root=$(git rev-parse --show-toplevel)
cd "$root"

case "${DATABASE_URL:-}" in
  *@localhost:* | *@localhost/* | *@127.0.0.1:* | *@127.0.0.1/*) ;;
  *) echo "DATABASE_URL must point at a disposable local database" >&2; exit 2 ;;
esac

inject=0
report=""
for arg in "$@"; do
  case "$arg" in
    --inject) inject=1 ;;
    *) report=$arg ;;
  esac
done
report=${report:-$root/.perf/$(git rev-parse --short HEAD)}
report=$(mkdir -p "$report" && cd "$report" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

now() { date +%s%N; }
ms() { echo $(( ($2 - $1) / 1000000 )); }

go_guard() {
  (cd server/internal/handler && MULTICA_PERF_GUARD=1 MULTICA_PERF_REPORT_DIR="$1" \
    "$work/handler.test" -test.run '^(TestPerfRegressionGuard|TestPerfGuardFailuresDetectsGrowth)$' -test.count=1 -test.v)
}
board_guard() {
  (cd packages/views && MULTICA_PERF_GUARD=1 MULTICA_PERF_REPORT_DIR="$1" \
    pnpm exec vitest run issues/components/board-view.perf.test.tsx)
}

start=$(now)
(cd server && go run ./cmd/migrate up >/dev/null)
(cd server && go test -c -o "$work/handler.test" ./internal/handler)
setup_done=$(now)

if [ "$inject" = 1 ]; then
  patches=(scripts/perf/inject-pr-summaries-n-plus-one.patch scripts/perf/inject-board-mount-all.patch)
  files=(server/internal/handler/github.go packages/views/issues/components/board-column.tsx)
  if ! git diff --quiet -- "${files[@]}"; then
    echo "refusing to inject: ${files[*]} have local edits" >&2
    exit 2
  fi
  trap 'git checkout -- "${files[@]}"; rm -rf "$work"' EXIT
  for p in "${patches[@]}"; do git apply "$p"; done
  (cd server && go test -c -o "$work/handler.test" ./internal/handler)
  caught=0
  go_guard "$work/inject" && echo "backend guard MISSED the injected N+1" >&2 || caught=$((caught + 1))
  board_guard "$work/inject" && echo "board guard MISSED the injected mount-all" >&2 || caught=$((caught + 1))
  echo "injected regressions caught: $caught/2"
  [ "$caught" = 2 ]
  exit
fi

go_guard "$report"
backend_done=$(now)
board_guard "$report"
board_done=$(now)

cat >"$report/timing.json" <<EOF
{
  "commit": "$(git rev-parse HEAD)",
  "setup_ms": $(ms "$start" "$setup_done"),
  "backend_ms": $(ms "$setup_done" "$backend_done"),
  "board_ms": $(ms "$backend_done" "$board_done"),
  "total_ms": $(ms "$start" "$board_done")
}
EOF
cat "$report/timing.json"
