#!/usr/bin/env bash
# Simulated read-path benchmark on 10 and 1,000 synthetic issues.
#
#   DATABASE_URL=postgres://user:pass@localhost:5432/db scripts/perf/regression-guard.sh [report-dir]
#   DATABASE_URL=... scripts/perf/regression-guard.sh --inject
#
# Needs a disposable local PostgreSQL 17 (the URL must point at localhost) and
# installed pnpm dependencies. It migrates the database, runs the backend guard
# (statement counts per read must not grow with the workspace) and the board
# and thread render guards (mounted rows and commits must not grow with data),
# plus the daemon claim plan guard (no queue sequential scan at 1,000 tasks),
# and writes report.json, board-report.json, thread-report.json and
# timing.json to report-dir.
#
# --inject applies each scripts/perf/inject-*.patch, expects its guard to fail,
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
ui_guard() {
  (cd packages/views && MULTICA_PERF_GUARD=1 MULTICA_PERF_REPORT_DIR="$1" \
    pnpm exec vitest run issues/components/board-view.perf.test.tsx issues/components/comment-thread.perf.test.tsx)
}

for tool in go pnpm git; do
  command -v "$tool" >/dev/null || { echo "$tool is not on PATH" >&2; exit 2; }
done

start=$(now)
(cd server && go run ./cmd/migrate up >/dev/null)
(cd server && go test -c -o "$work/handler.test" ./internal/handler)
setup_done=$(now)

if [ "$inject" = 1 ]; then
  # guard|patch|file|failure. Each patch is applied alone, so one miss cannot
  # hide behind another. A case counts only when its guard exits non-zero AND
  # prints that guard's own failure: a missing tool, a compile or import error
  # or a database crash also exits non-zero, and must not certify the proof.
  cases=(
    "go|inject-claim-seq-scan.patch|server/internal/handler/perf_regression_test.go|daemon_claim: sequential scan of agent_task_queue at 1000 tasks"
    "go|inject-pr-summaries-n-plus-one.patch|server/internal/handler/github.go|pull_request_summaries: [0-9]+ statements at 10 issues but [0-9]+ at 1000 issues \(N\+1\)"
    "board-view|inject-board-mount-all.patch|packages/views/issues/components/board-column.tsx|AssertionError: mounted cards at 1000: expected [0-9]+ to be less than or equal to"
    "board-view|inject-board-blank.patch|packages/views/issues/components/board-column.tsx|AssertionError: blank column at 1000: expected 0 to be greater than 0"
    "comment-thread|inject-thread-mount-all.patch|packages/views/issues/components/virtual-thread-row.tsx|AssertionError: mounted replies at 1000: expected [0-9]+ to be less than or equal to"
  )
  files=()
  for c in "${cases[@]}"; do IFS='|' read -r _ _ file _ <<<"$c"; files+=("$file"); done
  # One file can carry several cases; list it once.
  mapfile -t files < <(printf '%s\n' "${files[@]}" | sort -u)
  if ! git diff --quiet -- "${files[@]}"; then
    echo "refusing to inject: ${files[*]} have local edits" >&2
    exit 2
  fi
  trap 'git checkout -- "${files[@]}"; rm -rf "$work"' EXIT
  caught=0
  for c in "${cases[@]}"; do
    IFS='|' read -r guard patch file failure <<<"$c"
    git apply "scripts/perf/$patch"
    log="$work/${patch%.patch}.log"
    set +e
    if [ "$guard" = go ]; then
      (cd server && go test -c -o "$work/handler.test" ./internal/handler) >"$log" 2>&1 &&
        go_guard "$work/inject" >>"$log" 2>&1
    else
      (cd packages/views && NO_COLOR=1 MULTICA_PERF_GUARD=1 pnpm exec vitest run "issues/components/$guard.perf.test.tsx") >"$log" 2>&1
    fi
    status=$?
    set -e
    git checkout -- "$file"
    if [ "$status" -ne 0 ] && grep -Eq "$failure" "$log"; then
      caught=$((caught + 1))
      echo "caught: $patch: $(grep -Eo "$failure" "$log" | head -1)"
    else
      echo "NOT PROVEN: $patch (exit $status, expected failure not found); last lines:" >&2
      tail -n 15 "$log" >&2
    fi
  done
  echo "injected regressions caught: $caught/${#cases[@]}"
  [ "$caught" = "${#cases[@]}" ]
  exit
fi

go_guard "$report"
backend_done=$(now)
ui_guard "$report"
ui_done=$(now)

cat >"$report/timing.json" <<EOF
{
  "commit": "$(git rev-parse HEAD)",
  "setup_ms": $(ms "$start" "$setup_done"),
  "backend_ms": $(ms "$setup_done" "$backend_done"),
  "ui_ms": $(ms "$backend_done" "$ui_done"),
  "total_ms": $(ms "$start" "$ui_done")
}
EOF
cat "$report/timing.json"
