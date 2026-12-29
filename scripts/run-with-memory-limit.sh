#!/usr/bin/env bash
# Provider launch wrapper for a Linux systemd user daemon (for example,
# MULTICA_CLAUDE_PATH). Set AGENT_SCOPE_CLI to the real provider executable.
has_uid_memory_headroom() {
  local uid_cgroup=$1 ceiling=$2 limit used key bytes reclaimable=0
  read -r limit <"$uid_cgroup/memory.max" || return 1
  [[ $limit != max ]] || return 0
  read -r used <"$uid_cgroup/memory.current" || return 1
  # Build cache can stay charged after exit. Estimate pressure after the
  # kernel reclaims inactive file pages and reclaimable slab objects.
  while read -r key bytes; do
    case "$key" in
      inactive_file|slab_reclaimable) reclaimable=$((reclaimable + bytes)) ;;
    esac
  done <"$uid_cgroup/memory.stat" || return 1
  # The two reads can straddle a change in usage.
  used=$(( used > reclaimable ? used - reclaimable : 0 ))
  (( used + ceiling + 512 * 1024 * 1024 <= limit ))
}

# Allow deterministic tests of accounting with cgroup file fixtures.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0
set -euo pipefail

refuse() {
  printf 'multica memory scope: %s\n' "$*" >&2
  exit 1
}

cli=${AGENT_SCOPE_CLI:-}
[[ $cli = /* && -x $cli && ! $cli -ef $0 ]] ||
  refuse 'AGENT_SCOPE_CLI must point to the real provider executable'

# The daemon also uses this executable for its lightweight version probe.
if [[ $# == 1 && $1 == --version ]]; then
  exec "$cli" "$@"
fi

memory=${AGENT_SCOPE_MEMORY_BYTES-1610612736}
[[ $memory =~ ^[1-9][0-9]{7,9}$ ]] &&
  (( memory >= 32 * 1024 * 1024 && memory % (1024 * 1024) == 0 )) ||
  refuse 'AGENT_SCOPE_MEMORY_BYTES must be a whole number of MiB in bytes (at least 32 MiB)'
shm=$(( memory / 2 < 536870912 ? memory / 2 : 536870912 ))

IFS= read -r cgroup </proc/self/cgroup
user_group="/user.slice/user-$UID.slice/user@$UID.service"
case "$cgroup" in
  "0::${user_group}/"*.service) ;;
  *) refuse 'the launcher must run inside a cgroup v2 systemd user service' ;;
esac
read -r controllers <"/sys/fs/cgroup$user_group/cgroup.controllers"
[[ " $controllers " == *' memory '* ]] || refuse 'the user manager lacks the memory controller'
# A per-run limit cannot prevent an OOM in the shared UID slice if other
# processes already use its budget. Preserve some headroom for the daemon.
has_uid_memory_headroom "/sys/fs/cgroup${user_group%/*}" "$memory" ||
  refuse 'the UID slice lacks headroom for this run and the daemon'
daemon_unit=${cgroup##*/}
IFS= read -r scope_id </proc/sys/kernel/random/uuid
scope="multica-run-$scope_id.scope"

cleanup() {
  local status=$?
  # A finished scope is collected automatically. A scope with detached tools
  # must be stopped before returning ownership to the daemon.
  if ! /usr/bin/systemctl --user --quiet stop "$scope" 2>/dev/null; then
    if [[ $(/usr/bin/systemctl --user show "$scope" -P LoadState) != not-found ]]; then
      printf 'multica memory scope: could not stop %s\n' "$scope" >&2
      status=1
    fi
  fi
  exit "$status"
}

cancel() {
  # Cancel systemd-run even if the signal arrives during scope registration.
  if [[ -n ${runner:-} ]]; then
    kill -TERM "$runner" 2>/dev/null || true
  fi
  exit "$1"
}

trap cleanup EXIT
trap 'cancel 129' HUP
trap 'cancel 130' INT
trap 'cancel 143' TERM
exec 3<&0
/usr/bin/systemd-run --user --scope --quiet --collect --expand-environment=no --unit="$scope" \
  --description="Multica provider process" --slice=app.slice -p "BindsTo=$daemon_unit" -p "After=$daemon_unit" \
  -p "MemoryMax=$memory" -p MemorySwapMax=0 -p OOMPolicy=kill -p TimeoutStopSec=5s \
  -- /usr/bin/bash -c '
    set -euo pipefail
    scope=$1 memory=$2 shm=$3
    shift 3
    IFS= read -r cgroup </proc/self/cgroup
    here=/sys/fs/cgroup${cgroup#0::}
    if [[ ${here##*/} != "$scope" || $(<"$here/memory.max") != "$memory" ||
          $(<"$here/memory.swap.max") != 0 ]]; then
      printf "multica memory scope: cgroup limits were not applied\n" >&2
      exit 1
    fi
    exec /usr/bin/bwrap --die-with-parent --unshare-ipc --bind / / --dev-bind /dev /dev \
      --size "$shm" --perms 1777 --tmpfs /dev/shm -- "$@"
  ' bash "$scope" "$memory" "$shm" "$cli" "$@" <&3 3<&- &
runner=$!
exec 3<&-
status=0
wait "$runner" 2>/dev/null || status=$?
if (( status == 137 )); then
  printf 'multica memory scope: %s was killed (memory limit %s bytes)\n' "$scope" "$memory" >&2
fi
exit "$status"
