#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
mkdir "$scratch/bin"
cat > "$scratch/bin/go" <<'GO'
#!/usr/bin/env bash
[[ ${RUNTIME_FALLBACK_ISOLATED_DB:-} == 1 ]] || { echo 'missing isolated DB opt-in' >&2; exit 98; }
cat "$HARNESS_TRANSCRIPT"
exit "${HARNESS_EXIT:-0}"
GO
chmod +x "$scratch/bin/go"
export PATH="$scratch/bin:$PATH" HARNESS_TRANSCRIPT="$scratch/output"
export DATABASE_URL=postgres://example.invalid/test
unset RUNTIME_FALLBACK_ISOLATED_DB
runner="$root/scripts/runtime-fallback-harness.sh"
printf '%s\n' '--- SKIP: TestRuntimeFallbackHarness (0.00s)' 'PASS' > "$scratch/output"
if bash "$runner" > "$scratch/log" 2>&1; then
  echo 'FAIL: a skipped database replay was accepted' >&2; exit 1
fi
for i in {1..9}; do
  echo "scenario-$i hours=2 started=50 stranded=0" >> "$scratch/output"
done
# Nine summary lines do not turn a skipped run into proof.
if bash "$runner" > "$scratch/log" 2>&1; then
  echo 'FAIL: skip with summaries was accepted' >&2; exit 1
fi
sed -i '1,2d' "$scratch/output"
echo '--- PASS: TestRuntimeFallbackHarness (1.00s)' >> "$scratch/output"
if bash "$runner" > "$scratch/log" 2>&1; then
  echo 'FAIL: missing started-recovery results were accepted' >&2; exit 1
fi
for i in {1..3}; do
  echo "started-recovery scenario-$i completed_elsewhere=2 failed_no_retry=0 stuck=0 run_twice=0" >> "$scratch/output"
done
bash "$runner" > "$scratch/log" 2>&1
if RUNTIME_FALLBACK_TRIALS=oops bash "$runner" > "$scratch/log" 2>&1; then
  echo 'FAIL: invalid trial count was accepted' >&2; exit 1
fi
if DATABASE_URL= bash "$runner" > "$scratch/log" 2>&1; then
  echo 'FAIL: missing database was accepted' >&2; exit 1
fi
if HARNESS_EXIT=1 bash "$runner" > "$scratch/log" 2>&1; then
  echo 'FAIL: failed go test was accepted' >&2; exit 1
fi
echo 'PASS: skipped replay, invalid input, missing DB and test failure rejected; valid replay accepted'
