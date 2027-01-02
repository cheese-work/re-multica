#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "Usage: $0 run -- COMMAND [ARG...] | {start|stop} NAME" >&2
  echo "Set TEST_DB_ENGINE to podman or docker to choose a container engine." >&2
}

if [[ ${1:-} == --help ]]; then
  usage
  exit 0
fi
action=${1:-}
case "$action" in
  run)
    [[ $# -ge 3 && $2 == -- ]] || { usage; exit 2; }
    shift 2
    name="multica-test-db-$$-$RANDOM"
    ;;
  start|stop|start-in-pod)
    [[ ( $# == 2 && $action != start-in-pod ) || ( $# == 3 && $action == start-in-pod ) ]] || { usage; exit 2; }
    name=$2
    [[ $name =~ ^[a-zA-Z0-9][a-zA-Z0-9_.-]*$ ]] || { usage; exit 2; }
    ;;
  *) usage; exit 2 ;;
esac

engine=${TEST_DB_ENGINE:-}
if [[ -z $engine ]]; then
  if command -v podman >/dev/null; then
    engine=podman
  else
    engine=docker
  fi
fi
if [[ $engine != podman && $engine != docker ]] || ! command -v "$engine" >/dev/null; then
  echo "A working Podman or Docker CLI is required." >&2
  exit 1
fi

label=io.multica.test-db
remove() {
  local options=()
  [[ $engine != podman ]] || options+=(--ignore)
  "$engine" rm --force ${options[@]+"${options[@]}"} "$1" >/dev/null
}

if [[ $action == stop ]]; then
  details=$("$engine" inspect --type container \
    --format '{{.Id}} {{index .Config.Labels "io.multica.test-db"}}' "$name")
  read -r container owner <<< "$details"
  if [[ ! $container =~ ^[0-9a-f]{64}$ || $owner != true ]]; then
    echo "Refusing to remove '$name': it was not created by test-db.sh." >&2
    exit 1
  fi
  remove "$container"
  exit 0
fi

image=docker.io/pgvector/pgvector:pg17
if [[ $action == start-in-pod ]]; then
  # The preview owns its pod and bounds its lifetime independently of agent runs.
  [[ $engine == podman && $# == 3 && -n ${POSTGRES_PASSWORD:-} ]] || exit 2
  "$engine" run --detach --rm --timeout 7200 --pod "$3" --name "$name" \
    --label "$label=true" --env POSTGRES_PASSWORD --env POSTGRES_DB --env POSTGRES_USER \
    --tmpfs /var/lib/postgresql/data:rw,size=512m "$image" >/dev/null
  exit 0
fi

options=()
if [[ $engine == podman ]]; then
  timeout=${TEST_DB_MAX_SECONDS:-7200}
  [[ $timeout =~ ^[1-9][0-9]{0,4}$ ]] || { echo "Invalid TEST_DB_MAX_SECONDS." >&2; exit 2; }
  options+=(--timeout "$timeout")
fi
if [[ -n ${MULTICA_TASK_ID:-} ]]; then
  if [[ $engine != podman ]]; then
    echo "Multica runs require Podman for test database cleanup." >&2
    exit 2
  fi
  options+=(--label "io.multica.run-id=$MULTICA_TASK_ID")
  [[ -z ${MULTICA_ISSUE_ID:-} ]] || options+=(--label "io.multica.issue-id=$MULTICA_ISSUE_ID")
fi

password=$(od -An -N16 -tx1 /dev/urandom | tr -d '[:space:]')
container=$(POSTGRES_PASSWORD="$password" "$engine" create --rm \
  --name "$name" --label "$label=true" --log-driver none ${options[@]+"${options[@]}"} \
  --publish 127.0.0.1::5432 --env POSTGRES_PASSWORD \
  --tmpfs /var/lib/postgresql/data:rw,size=2g \
  "$image" -c fsync=off)

trap 'remove "$container"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
"$engine" start "$container" >/dev/null

for (( attempt=0; attempt<60; attempt++ )); do
  # The image runs a socket-only server during init. Wait for the TCP listener.
  if "$engine" exec "$container" pg_isready -q -h 127.0.0.1 -U postgres -d postgres; then
    address=$("$engine" port "$container" 5432/tcp)
    if [[ ! $address =~ ^127\.0\.0\.1:[0-9]+$ ]]; then
      echo "Expected one loopback port for '$name', got '$address'." >&2
      exit 1
    fi
    url="postgresql://postgres:$password@$address/postgres?sslmode=disable"
    if [[ $action == run ]]; then
      DATABASE_URL="$url" TEST_DATABASE_URL="$url" "$@"
    else
      printf '%s\n' "$url"
      trap - EXIT
    fi
    exit 0
  fi
  if [[ $("$engine" inspect --type container --format '{{.State.Running}}' "$container") != true ]]; then
    break
  fi
  sleep 1
done

echo "PostgreSQL did not become ready in '$name'." >&2
exit 1
