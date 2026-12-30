#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "Usage: $0 {start|stop} NAME" >&2
  echo "Set TEST_DB_ENGINE to podman or docker to choose a container engine." >&2
}

if [[ ${1:-} == --help ]]; then
  usage
  exit 0
fi
if [[ $# != 2 || ! $1 =~ ^(start|stop)$ || ! $2 =~ ^[a-zA-Z0-9][a-zA-Z0-9_.-]*$ ]]; then
  usage
  exit 2
fi
action=$1
name=$2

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
if [[ $action == stop ]]; then
  details=$("$engine" inspect --type container \
    --format '{{.Id}} {{index .Config.Labels "io.multica.test-db"}}' "$name")
  read -r container owner <<< "$details"
  if [[ ! $container =~ ^[0-9a-f]{64}$ || $owner != true ]]; then
    echo "Refusing to remove '$name': it was not created by test-db.sh." >&2
    exit 1
  fi
  "$engine" rm --force --volumes "$container" >/dev/null
  exit 0
fi

password=$(od -An -N16 -tx1 /dev/urandom | tr -d '[:space:]')
container=$(POSTGRES_PASSWORD="$password" "$engine" create \
  --name "$name" --label "$label=true" --log-driver none \
  --publish 127.0.0.1::5432 --env POSTGRES_PASSWORD \
  --tmpfs /var/lib/postgresql/data:rw,size=2g \
  docker.io/pgvector/pgvector:pg17 -c fsync=off)

trap '"$engine" rm --force --volumes "$container" >/dev/null' EXIT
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
    printf 'postgresql://postgres:%s@%s/postgres?sslmode=disable\n' "$password" "$address"
    trap - EXIT
    exit 0
  fi
  if [[ $("$engine" inspect --type container --format '{{.State.Running}}' "$container") != true ]]; then
    break
  fi
  sleep 1
done

echo "PostgreSQL did not become ready in '$name'." >&2
exit 1
