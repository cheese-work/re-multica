#!/usr/bin/env bash
# Integration test. Requires a Linux systemd user manager and bubblewrap.
set -euo pipefail
wrapper=$(realpath "${1:-$(dirname "$0")/run-with-memory-limit.sh}")
test_dir=$(mktemp -d "${TMPDIR:-/tmp}/multica-run-test.XXXXXXXX")
unit="${test_dir##*/}.service"
trap 'systemctl --user --quiet stop "$unit" 2>/dev/null || true; rm -r -- "$test_dir"' EXIT

cat >"$test_dir/fixture" <<'PY'
#!/usr/bin/env python3
import os
import pathlib
import subprocess
import sys

if sys.argv[1:] == ["--version"]:
    print("fixture 1.0")
    sys.exit(0)
group = pathlib.Path("/sys/fs/cgroup" + pathlib.Path("/proc/self/cgroup").read_text().strip()[3:])
assert group.name.startswith("multica-run-") and group.name.endswith(".scope"), group
assert (group / "memory.max").read_text().strip() == os.environ["MULTICA_RUN_MEMORY_BYTES"]
assert (group / "memory.swap.max").read_text().strip() == "0"
assert pathlib.Path.cwd() == pathlib.Path(os.environ["TEST_DIR"])
assert os.environ["TEST_VALUE"] == "inherited"
mode = sys.argv[1]
marker = pathlib.Path("/dev/shm") / os.environ["TEST_MARKER"]
assert not marker.exists()
marker.write_bytes(b"private")
if mode == "oom":
    blocks = [bytearray(b"x" * (1024 * 1024)) for _ in range(100)]
    sys.exit(0)
if mode == "wait":
    pathlib.Path("ready").write_text(group.name + "\n")
    pathlib.Path("release").read_bytes()
if mode == "detach":
    proc = subprocess.Popen(["/usr/bin/sleep", "60"], start_new_session=True,
                            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    pathlib.Path("detached").write_text(str(proc.pid))
if mode == "control":
    assert input() == "stdin control"
    assert sys.argv[2:] == ["${MULTICA_RUN_MEMORY_BYTES}", "two words"]
    print("stdout control")
    sys.exit(23)
PY
chmod +x "$test_dir/fixture"

# The transient service stands in for the daemon. Preserve provider argv and stdio.
systemd-run --user --quiet --wait --collect --pipe --unit="$unit" --working-directory="$test_dir" \
  --setenv="MULTICA_SCOPED_CLI=$test_dir/fixture" --setenv="MULTICA_RUN_MEMORY_BYTES=67108864" \
  --setenv="TEST_DIR=$test_dir" --setenv="TEST_MARKER=${test_dir##*/}" --setenv="TEST_VALUE=inherited" \
  -- /usr/bin/timeout 30s /usr/bin/bash -s -- "$wrapper" <<'BASH'
set -euo pipefail
wrapper=$1
# Red test: invoke the bare executable from the same stand-in service.
if [[ $wrapper == */fixture ]]; then wrapper=$MULTICA_SCOPED_CLI; fi

test "$("$wrapper" --version)" = "fixture 1.0"
status=0
printf 'stdin control\n' | "$wrapper" control '${MULTICA_RUN_MEMORY_BYTES}' 'two words' >control.out || status=$?
test "$status" = 23
test "$(cat control.out)" = 'stdout control'

mkfifo ready release
"$wrapper" wait &
sibling=$!
read -r sibling_scope <ready
status=0
"$wrapper" oom || status=$?
test "$status" = 137
systemctl --user --quiet is-active "$sibling_scope"
printf '.' >release
wait "$sibling"

"$wrapper" detach
pid=$(cat detached)
# A dead process may remain briefly as a zombie.
if [[ -r /proc/$pid/stat ]]; then
  test "$(sed -n 's/^.*) \([A-Z]\) .*/\1/p' "/proc/$pid/stat")" = Z
fi
"$wrapper" wait &
cancelled=$!
read -r cancelled_scope <ready
kill -TERM "$cancelled"
status=0
wait "$cancelled" || status=$?
test "$status" = 143
test "$(systemctl --user show "$cancelled_scope" -P ActiveState)" = inactive

status=0
MULTICA_RUN_MEMORY_BYTES=garbage "$wrapper" control || status=$?
test "$status" = 1
test ! -e "/dev/shm/$TEST_MARKER"
echo 'PASS: scoped OOM, sibling, retry, cancellation, detached cleanup, private shm, argv, cwd and stdio'
BASH
