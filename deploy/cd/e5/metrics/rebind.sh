#!/usr/bin/env bash
set -euo pipefail

install_dir=$(cd "$(dirname "$0")" && pwd -P)
expected="${1:?Pass the full backend container ID from the target check}"
[[ $expected =~ ^[a-f0-9]{64}$ ]]
region=$(<"$install_dir/region")
case "$region" in
  us|eu) ;;
  *) echo "The installed region must be us or eu" >&2; exit 2 ;;
esac

current=$(podman inspect --format '{{.Id}}' multica-upstream_backend_1)
if [[ $current != "$expected" ]]; then
  echo "Backend changed. Repeat the read-only target check." >&2
  exit 1
fi
exec bash "$install_dir/run.sh" "$region" "$expected"
