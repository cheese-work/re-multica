#!/usr/bin/env bash
set -euo pipefail
[[ $(hostname -s) == congvc-e5 && $(id -un) == congvc2 ]]
dir=$(cd "$(dirname "$0")" && pwd -P)
name=multica-v2-posthog-metrics
state="${STATE_DIRECTORY:?}/freshness"

podman secret exists "$name" || {
  status=$?
  if (( status != 1 )); then
    echo 'Could not check the Podman secret store' >&2
    exit "$status"
  fi
  echo 'Metrics waiting for a PostHog token'
  exit 0
}
metadata=$(podman secret inspect --format '{{.ID}} {{index .Spec.Labels "multica.metrics.region"}}' "$name")
read -r secret_id region <<<"$metadata"
[[ $secret_id =~ ^[[:alnum:]]+$ ]]
case "$region" in
  us|eu) ;;
  *) echo 'PostHog secret has no valid region' >&2; exit 1 ;;
esac
backend=$(podman inspect --format '{{.Id}}' multica-upstream_backend_1)
[[ $backend =~ ^[a-f0-9]{64}$ ]]
[[ $(podman inspect --format '{{.State.Status}}' "$backend") == running ]]

running=$(podman inspect --format '{{.State.Status}} {{index .Config.Labels "multica.metrics.backend"}}' "$name" 2>/dev/null || true)
collector=-
if [[ $running == "running $backend" ]] || bash "$dir/run.sh" "$region" "$backend"; then
  collector=$(podman inspect --format '{{.Id}}' "$name")
  [[ $collector =~ ^[a-f0-9]{64}$ ]]
fi
now=$(date +%s)
previous_backend= previous_secret= previous_collector=
last=0
since=$now
if [[ -r $state ]]; then
  read -r previous_backend previous_secret previous_collector last since <"$state"
fi
# A new collector has a new counter, but the export deadline follows the backend and secret.
if [[ $backend != "$previous_backend" || $secret_id != "$previous_secret" || ! $since =~ ^[0-9]+$ ]]; then
  since=$now
fi
if [[ $backend != "$previous_backend" || $secret_id != "$previous_secret" ||
      $collector != "$previous_collector" || ! $last =~ ^[0-9]+$ ]]; then
  last=0
fi

if [[ $collector != - ]]; then
  # Read the collector's own metrics through the backend's loopback namespace.
  count=$(
    timeout 5s podman exec "$backend" wget -qO- http://127.0.0.1:18888/metrics |
      awk '/^otelcol_exporter_sent_metric_points(_total)?\{/ && index($1, "exporter=\"otlp_http/posthog\"") && $2 ~ /^[0-9]+([.][0-9]+)?([eE][+-]?[0-9]+)?$/ {sum += $2} END {printf "%.0f\n", sum}'
  ) || count=$last
  if (( count > last )); then
    last=$count
    since=$now
  fi
fi
printf '%s %s %s %s %s\n' "$backend" "$secret_id" "$collector" "$last" "$since" >"$state.next"
mv -f "$state.next" "$state"
if (( now - since >= 180 )); then
  echo 'Metrics stale: no successful export in 180 seconds' >&2
  exit 1
fi
if [[ $collector == - ]]; then
  echo 'Metrics collector failed to start' >&2
  exit 1
fi
if (( last == 0 )); then
  echo 'Metrics waiting for first successful export'
else
  echo "Metrics last successful export observed $((now - since)) seconds ago"
fi
