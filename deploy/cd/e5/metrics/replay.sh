#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
dir=$(pwd -P)
tmp=$(mktemp -d "$dir/.replay.XXXXXX")
source_name=rc1180-source-$$
collector_name=rc1180-collector-$$
collector=docker.io/otel/opentelemetry-collector-contrib@sha256:388054389612c69d0387ecac256338e4086f6cf072fc8feafb6ce7968dc6946c
fixture=docker.io/library/python@sha256:c0f2c86bffc717a7b42cb53ff6022ff5f51f25f355ef496fca4b06b316e78fcd
cleanup() {
  podman stop --ignore -t 1 "$collector_name" "$source_name" >/dev/null
  rm -f "$tmp/config.yaml" "$tmp/snapshot"
  rmdir "$tmp"
}
trap cleanup EXIT
sed -e 's/scrape_interval: 60s/scrape_interval: 6s/' \
    -e '/otlp_http\/posthog:$/a\    encoding: json' collector.yaml >"$tmp/config.yaml"
fixture_args=()
case "${1:-}" in
  snapshot)
    umask 077
    cat >"$tmp/snapshot"
    chmod a+r "$tmp/snapshot"
    fixture_args=(--volume "$tmp/snapshot:/snapshot:ro")
    ;;
  unfiltered)
    sed -i 's/, transform\/allowlist//' "$tmp/config.yaml"
    ;;
  "") ;;
  *) exit 2 ;;
esac
input=()
[[ ${1:-} != snapshot ]] || input=(/snapshot)
podman run --pull=never --rm -d --name "$source_name" --network bridge \
  --volume "$dir/fixture.py:/fixture.py:ro" "${fixture_args[@]}" "$fixture" \
  python /fixture.py "${input[@]}" >/dev/null
ns=$(podman inspect --format '{{.NetworkSettings.SandboxKey}}' "$source_name")
podman run --pull=never --rm -d --name "$collector_name" --network "ns:$ns" \
  --cpus=0.25 --memory=256m --memory-swap=256m --read-only --read-only-tmpfs=false \
  --cap-drop=all --security-opt=no-new-privileges --log-opt=max-size=1m \
  --volume "$tmp/config.yaml:/collector.yaml:ro" \
  -e METRICS_ENDPOINT=http://127.0.0.1:4318/i/v1/metrics -e METRICS_TOKEN=phc_fixture \
  "$collector" --config=/collector.yaml >/dev/null
for attempt in {1..30}; do
  logs=$(podman logs "$source_name" 2>&1)
  if [[ $logs == *PASS:* || $logs == *FAIL:* ]]; then
    printf '%s\n' "$logs"
    [[ $logs == *"receiver returned 503"* ]]
    podman stats --no-stream --format '{{.MemUsage}}' "$collector_name"
    podman inspect --size --format 'collector writable layer={{.SizeRw}} B' "$collector_name"
    podman stop -t 1 "$source_name" >/dev/null
    if podman container exists "$source_name"; then
      echo "fixture backend was not removed while collector was running" >&2
      exit 1
    fi
    podman container exists "$collector_name"
    echo "fixture backend removed independently of collector"
    [[ $logs == *PASS:* && $logs != *FAIL:* ]]
    exit
  fi
  sleep 1
done
printf '%s\n' "$logs"
podman logs "$collector_name"
exit 1
