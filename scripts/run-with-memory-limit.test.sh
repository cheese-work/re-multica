#!/usr/bin/env bash
# Integration test. Requires a Linux systemd user manager and bubblewrap.
set -euo pipefail
wrapper=$(realpath "${1:-$(dirname "$0")/run-with-memory-limit.sh}")
test_dir=$(mktemp -d "${TMPDIR:-/tmp}/multica-run-test.XXXXXXXX")
unit="${test_dir##*/}.service"
trap 'systemctl --user --quiet stop "$unit" 2>/dev/null || true; rm -r -- "$test_dir"' EXIT

# A build can leave 2.5 GiB charged to a 4 GiB UID slice. Admit a new
# 1.5 GiB run with 512 MiB reserved if the excess is reclaimable.
if [[ $wrapper != */fixture ]]; then
  source "$wrapper"
  printf '%s\n' 4294967296 >"$test_dir/memory.max"
  printf '%s\n' 2684354560 >"$test_dir/memory.current"
  printf '%s\n' 'inactive_file 402653184' 'slab_reclaimable 268435456' >"$test_dir/memory.stat"
  has_uid_memory_headroom "$test_dir" 1610612736 || {
    echo 'FAIL: reclaimable file cache and slab blocked admission' >&2
    exit 1
  }
  printf '%s\n' 'inactive_file 0' 'slab_reclaimable 0' 'shmem 671088640' >"$test_dir/memory.stat"
  if has_uid_memory_headroom "$test_dir" 1610612736; then
    echo 'FAIL: admitted a run without enough reclaimable memory' >&2
    exit 1
  fi
  echo 'PASS: UID headroom admits reclaimable cache and refuses unreclaimable usage'
fi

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
assert (group / "memory.max").read_text().strip() == os.environ["AGENT_SCOPE_MEMORY_BYTES"]
assert (group / "memory.swap.max").read_text().strip() == "0"
assert pathlib.Path.cwd() == pathlib.Path(os.environ["TEST_DIR"])
assert os.environ["TEST_VALUE"] == "inherited"
mode = sys.argv[1]
marker = pathlib.Path("/dev/shm") / os.environ["TEST_MARKER"]
assert not marker.exists()
marker.write_bytes(b"private")
if mode == "exit137":
    sys.exit(137)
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
    assert sys.argv[2:] == ["${AGENT_SCOPE_MEMORY_BYTES}", "two words"]
    print("stdout control")
    sys.exit(23)
PY
chmod +x "$test_dir/fixture"

# The transient service stands in for the daemon. Preserve provider argv and stdio.
systemd-run --user --quiet --wait --collect --pipe --unit="$unit" --working-directory="$test_dir" \
  --setenv="AGENT_SCOPE_CLI=$test_dir/fixture" --setenv="AGENT_SCOPE_MEMORY_BYTES=67108864" \
  --setenv="TEST_DIR=$test_dir" --setenv="TEST_MARKER=${test_dir##*/}" --setenv="TEST_VALUE=inherited" \
  -- /usr/bin/timeout 30s /usr/bin/bash -s -- "$wrapper" <<'BASH'
set -euo pipefail
wrapper=$1
# Red test: invoke the bare executable from the same stand-in service.
if [[ $wrapper == */fixture ]]; then wrapper=$AGENT_SCOPE_CLI; fi

test "$("$wrapper" --version)" = "fixture 1.0"
status=0
printf 'stdin control\n' | "$wrapper" control '${AGENT_SCOPE_MEMORY_BYTES}' 'two words' >control.out || status=$?
test "$status" = 23
test "$(cat control.out)" = 'stdout control'

mkfifo ready release
"$wrapper" wait &
sibling=$!
read -r sibling_scope <ready
status=0
"$wrapper" exit137 2>plain.err || status=$?
test "$status" = 137
if grep -q 'was killed (memory limit' plain.err; then
  echo 'FAIL: a plain exit 137 was classified as a memory kill' >&2
  exit 1
fi
status=0
"$wrapper" oom 2>oom.err || status=$?
test "$status" = 137
grep -q 'was killed (memory limit 67108864 bytes)' oom.err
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
AGENT_SCOPE_MEMORY_BYTES=garbage "$wrapper" control || status=$?
test "$status" = 1
test ! -e "/dev/shm/$TEST_MARKER"
echo 'PASS: scoped OOM, sibling, retry, cancellation, detached cleanup, private shm, argv, cwd and stdio'
BASH
