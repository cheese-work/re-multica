#!/usr/bin/env bash
# Run against an already migrated, disposable Postgres database.
set -euo pipefail
: "${DATABASE_URL:?Set DATABASE_URL to a disposable migrated test database}"
export RUNTIME_FALLBACK_TRIALS=${RUNTIME_FALLBACK_TRIALS:-2}
if [[ ! "$RUNTIME_FALLBACK_TRIALS" =~ ^[1-9][0-9]*$ ]]; then
  echo 'RUNTIME_FALLBACK_TRIALS must be a positive integer' >&2
  exit 1
fi
# The sweep queries are global; the caller must supply a dedicated database.
export RUNTIME_FALLBACK_ISOLATED_DB=1
root=$(cd "$(dirname "$0")/.." && pwd)
transcript=$(mktemp)
trap 'rm -f "$transcript"' EXIT
cd "$root/server"
go test ./internal/service -run '^TestRuntimeFallback(Harness|StartedRecovery.*)$' -count=1 -v -timeout 10m | tee "$transcript"
# Service DB tests can skip on an unreachable database and still exit zero.
if grep -q -- '--- SKIP: TestRuntimeFallback' "$transcript" ||
   ! grep -q -- '--- PASS: TestRuntimeFallbackHarness ' "$transcript" ||
   [[ $(grep -c 'hours=.*started=.*stranded=' "$transcript") != 9 ]] ||
   [[ $(grep -c 'started-recovery .*completed_elsewhere=.*failed_no_retry=.*stuck=.*run_twice=' "$transcript") != 3 ]]; then
  echo 'Replay incomplete: require a non-skipped PASS, nine scenario/rule and three started-recovery summaries' >&2
  exit 1
fi
