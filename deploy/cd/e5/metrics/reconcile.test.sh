#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
# Detached Podman monitors must survive the reconcile shell's exit.
grep -Fxq 'KillMode=process' multica-v2-posthog-metrics.service
fixture=$(mktemp -d)
trap 'rm -f "$fixture"/{hostname,id,date,podman,run.sh,provision.sh,reconcile.sh,secret,hits,stale,freshness,freshness.next}; rmdir "$fixture"' EXIT
cp provision.sh reconcile.sh "$fixture/"
cat >"$fixture/hostname" <<'EOF'
#!/bin/bash
echo congvc-e5
EOF
cat >"$fixture/id" <<'EOF'
#!/bin/bash
echo congvc2
EOF
cat >"$fixture/date" <<'EOF'
#!/bin/bash
echo "$NOW"
EOF
cat >"$fixture/podman" <<'EOF'
#!/bin/bash
set -euo pipefail
case "$1 $2" in
  'secret create')
    [[ "$*" == 'secret create --label multica.metrics.region=eu multica-v2-posthog-metrics -' ]]
    [[ -z ${POSTHOG_TOKEN:-} && ! -e $STATE_DIRECTORY/secret && $(cat) == phc_fixture ]]
    touch "$STATE_DIRECTORY/secret"
    ;;
  'secret exists') test -e "$STATE_DIRECTORY/secret" ;;
  'secret inspect')
    [[ $4 == '{{.ID}} {{index .Spec.Labels "multica.metrics.region"}}' ]]
    echo 'secret1 eu'
    ;;
  'inspect --format')
    case "$3" in
      '{{.Id}}')
        if [[ $4 == multica-upstream_backend_1 ]]; then echo "$BACKEND"; else echo "$COLLECTOR"; fi
        ;;
      '{{.State.Status}}') echo running ;;
      *) printf '%s %s\n' "$STATUS" "$ATTACHED" ;;
    esac
    ;;
  "exec $BACKEND")
    [[ "$3 $4 $5" == 'wget -qO- http://127.0.0.1:18888/metrics' ]]
    if [[ $COUNT == down ]]; then exit 1; fi
    printf 'otelcol_exporter_sent_metric_points{exporter="otlp_http/posthog"} %s\n' "$COUNT"
    printf 'otelcol_exporter_sent_metric_points{exporter="unrelated"} 10000\n'
    ;;
  *) exit 98 ;;
esac
EOF
cat >"$fixture/run.sh" <<'EOF'
#!/bin/bash
set -euo pipefail
[[ $1 == eu && $2 == "$BACKEND" ]]
if [[ ${START_FAILURE:-} == yes ]]; then exit 1; fi
printf '%s\n' "$2" >>"$STATE_DIRECTORY/hits"
EOF
chmod +x "$fixture"/{hostname,id,date,podman}
export PATH="$fixture:/usr/bin:/bin" STATE_DIRECTORY="$fixture"
export BACKEND ATTACHED COLLECTOR STATUS NOW COUNT
BACKEND=$(printf '%064d' 1)
COLLECTOR=$(printf '%064d' 10)
ATTACHED=$BACKEND STATUS=running NOW=1000 COUNT=0

[[ $(bash "$fixture/reconcile.sh") == 'Metrics waiting for a PostHog token' ]]
[[ ! -e $fixture/hits && ! -e $fixture/freshness ]]
if printf '%s' invalid | bash "$fixture/provision.sh" eu; then exit 1; fi
[[ ! -e $fixture/secret ]]
result=$(printf '%s' phc_fixture | bash "$fixture/provision.sh" eu 2>&1)
[[ $result == 'Dedicated PostHog secret stored' ]]
if printf '%s' phc_fixture | bash "$fixture/provision.sh" eu; then exit 1; fi
[[ $(bash "$fixture/reconcile.sh") == 'Metrics waiting for first successful export' ]]
[[ ! -e $fixture/hits ]]

BACKEND=$(printf '%064d' 2)
COLLECTOR=$(printf '%064d' 11)
NOW=1030 COUNT=4
[[ $(bash "$fixture/reconcile.sh") == 'Metrics last successful export observed 0 seconds ago' ]]
[[ $(cat "$fixture/hits") == "$BACKEND" ]]
ATTACHED=$BACKEND STATUS=exited
COLLECTOR=$(printf '%064d' 12)
NOW=1060 COUNT=0
[[ $(bash "$fixture/reconcile.sh") == 'Metrics waiting for first successful export' ]]
[[ $(wc -l <"$fixture/hits") == 2 ]]
STATUS=running NOW=1240 COUNT=down
if bash "$fixture/reconcile.sh" >"$fixture/stale" 2>&1; then exit 1; fi
grep -qx 'Metrics stale: no successful export in 180 seconds' "$fixture/stale"
NOW=1270 COUNT=9
[[ $(bash "$fixture/reconcile.sh") == 'Metrics last successful export observed 0 seconds ago' ]]
[[ $(wc -l <"$fixture/hits") == 2 ]]
COUNT=0 STATUS=exited
for NOW in 1300 1330 1360 1390 1420; do
  COLLECTOR=$(printf '%064d' "$NOW")
  bash "$fixture/reconcile.sh" >/dev/null
done
NOW=1450 COLLECTOR=$(printf '%064d' 1450)
if bash "$fixture/reconcile.sh" >"$fixture/stale" 2>&1; then
  echo 'Collector recreation hid 180 seconds without a successful export' >&2
  exit 1
fi
grep -qx 'Metrics stale: no successful export in 180 seconds' "$fixture/stale"
NOW=1480 STATUS=running COUNT=1
[[ $(bash "$fixture/reconcile.sh") == 'Metrics last successful export observed 0 seconds ago' ]]
export START_FAILURE=yes
STATUS=exited
for NOW in 1510 1540 1570 1600 1630; do
  if bash "$fixture/reconcile.sh" >"$fixture/stale" 2>&1; then exit 1; fi
  grep -qx 'Metrics collector failed to start' "$fixture/stale"
done
NOW=1660
if bash "$fixture/reconcile.sh" >"$fixture/stale" 2>&1; then exit 1; fi
grep -qx 'Metrics stale: no successful export in 180 seconds' "$fixture/stale"
echo 'PASS: no token, stdin-only provisioning, backend replacement, reboot, stale export during collector churn and recovery'
