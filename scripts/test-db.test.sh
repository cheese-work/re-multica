#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
name="multica-test-db-smoke-$$-$RANDOM"
if [[ -z ${TEST_DB_ENGINE:-} ]]; then
  if command -v podman >/dev/null; then
    TEST_DB_ENGINE=podman
  else
    TEST_DB_ENGINE=docker
  fi
fi
export TEST_DB_ENGINE

url=$(bash test-db.sh start "$name")
trap 'bash test-db.sh stop "$name" >/dev/null 2>&1 || true' EXIT

[[ $url =~ ^postgresql://postgres:[0-9a-f]{32}@127\.0\.0\.1:[0-9]+/postgres\?sslmode=disable$ ]]
[[ $("$TEST_DB_ENGINE" port "$name" 5432/tcp) == 127.0.0.1:* ]]
volumes=$("$TEST_DB_ENGINE" inspect --type container \
  --format '{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}}{{println}}{{end}}{{end}}' "$name")
[[ -z $volumes ]]
if bash test-db.sh start "$name" >/dev/null 2>&1; then
  echo "A duplicate start should fail with the original DB still running" >&2
  exit 1
fi
[[ $("$TEST_DB_ENGINE" exec "$name" stat -f -c %T /var/lib/postgresql/data) == tmpfs ]]
[[ $("$TEST_DB_ENGINE" exec "$name" stat -f -c %T /var/lib/postgresql/data/pg_wal) == tmpfs ]]
[[ $("$TEST_DB_ENGINE" exec "$name" df -Pk /var/lib/postgresql/data | awk 'NR==2 {print $2}') == 2097152 ]]

sql() {
  "$TEST_DB_ENGINE" exec --user postgres "$name" psql -XAt -v ON_ERROR_STOP=1 -d postgres -c "$1"
}
[[ $(sql 'SHOW fsync') == off ]]
[[ $(sql 'SHOW server_version_num') == 17???? ]]
sql 'CREATE EXTENSION vector'
[[ $(sql "SELECT '[1,2]'::vector") == '[1,2]' ]]

bash test-db.sh stop "$name"
trap - EXIT
if "$TEST_DB_ENGINE" inspect --type container "$name" >/dev/null 2>&1; then
  echo "Test DB container still exists after stop" >&2
  exit 1
fi
echo "PASS: PostgreSQL 17 and vector on capped tmpfs, loopback only, removed on stop"

if [[ $TEST_DB_ENGINE == podman ]]; then
  run_id=$(cat /proc/sys/kernel/random/uuid)
  export TEST_DB_ENGINE TEST_DB_MAX_SECONDS=20 MULTICA_TASK_ID=$run_id
  mark=$(mktemp)
  trap 'rm -f "$mark"' EXIT
  export TEST_DB_KILL_MARK="$mark"
  set +e
  bash test-db.sh run -- bash -s <<'KILL_HELPER'
    [[ $DATABASE_URL == "$TEST_DATABASE_URL" && $DATABASE_URL == postgresql://* ]] || exit 1
    id=$(podman ps --filter "label=io.multica.run-id=$MULTICA_TASK_ID" --quiet)
    [[ -n $id ]] || exit 1
    mounts=$(podman inspect --type container --format '{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}}{{println}}{{end}}{{end}}' "$id")
    [[ -z $mounts ]] || exit 1
    printf "ready\n" > "$TEST_DB_KILL_MARK"
    kill -KILL "$PPID"
KILL_HELPER
  status=$?
  set -e
  [[ $status == 137 && $(cat "$mark") == ready ]]
  for (( attempt=0; attempt<30; attempt++ )); do
    [[ -n $(podman ps --all --filter "label=io.multica.run-id=$run_id" --quiet) ]] || break
    sleep 1
  done
  [[ -z $(podman ps --all --filter "label=io.multica.run-id=$run_id" --quiet) ]]
  echo "PASS: Podman removed the database after SIGKILL of the helper"
fi
