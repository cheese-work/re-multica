#!/usr/bin/env bash
set -euo pipefail

[[ $(hostname -s) == congvc-e5 && $(id -un) == congvc2 ]]
backend=multica-upstream_backend_1
name=multica-v2-posthog-metrics
image=docker.io/otel/opentelemetry-collector-contrib@sha256:388054389612c69d0387ecac256338e4086f6cf072fc8feafb6ce7968dc6946c
config="$(cd "$(dirname "$0")" && pwd -P)/collector.yaml"

case "${1:-}" in
  us|eu) endpoint="https://$1.i.posthog.com/i/v1/metrics" ;;
  *) echo "Usage: bash run.sh {us|eu} EXPECTED_BACKEND_ID" >&2; exit 2 ;;
esac

expected="${2:?The full backend container ID from the target check is required}"
actual=$(podman inspect --format '{{.Id}}' "$backend")
[[ $actual == "$expected" && $actual =~ ^[a-f0-9]{64}$ ]]
[[ $(podman inspect --format '{{.State.Status}}' "$actual") == running ]]
[[ $(podman inspect --format '{{.ImageName}}' "$actual") == ghcr.io/cheese-work/re-multica-backend@sha256:* ]]
ns=$(podman inspect --format '{{.NetworkSettings.SandboxKey}}' "$actual")
[[ $ns == "/run/user/$(id -u)/netns/"* && -e $ns ]]

# Retain a failed container so the operator can inspect its startup logs.
if podman container exists "$name"; then
  previous=$(podman inspect --format '{{index .Config.Labels "multica.metrics.backend"}}' "$name")
  [[ $previous =~ ^[a-f0-9]{64}$ ]]
  podman stop -t 5 "$name"
  podman rm "$name"
fi

podman run --pull=never -d --name "$name" --network "ns:$ns" \
  --label "multica.metrics.backend=$actual" \
  --cpus=0.25 --memory=256m --memory-swap=256m --read-only --read-only-tmpfs=false \
  --cap-drop=all --security-opt=no-new-privileges --log-opt=max-size=1m \
  --volume "$config:/collector.yaml:ro" \
  --secret multica-v2-posthog-metrics,type=env,target=METRICS_TOKEN \
  --env "METRICS_ENDPOINT=$endpoint" \
  "$image" --config=/collector.yaml

if [[ $(podman inspect --format '{{.State.Status}}' "$name") != running ]]; then
  podman logs --tail 30 "$name" >&2
  exit 1
fi
