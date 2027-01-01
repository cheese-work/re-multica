#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
sandbox=$(mktemp -d)
trap 'rm -f "$sandbox"/{podman,rebind.sh,region,run.sh,calls}; rmdir "$sandbox"' EXIT
cp rebind.sh "$sandbox/"
cat >"$sandbox/podman" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 4 && $1 == inspect && $2 == --format && $3 == '{{.Id}}' &&
   $4 == multica-upstream_backend_1 ]]
printf '%064d\n' 1
EOF
cat >"$sandbox/run.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$@" >>"$HOME/calls"
EOF
chmod +x "$sandbox/podman"
printf 'eu\n' >"$sandbox/region"
rebind() {
  env -i HOME="$sandbox" PATH="$sandbox:/usr/bin:/bin" bash "$sandbox/rebind.sh" "$@"
}
good=$(printf '%064d' 1)
stale=$(printf '%064d' 2)
rebind "$good"
[[ $(cat "$sandbox/calls") == "$(printf 'eu\n%s' "$good")" ]]
: >"$sandbox/calls"
if rebind "$stale" || [[ -s $sandbox/calls ]]; then
  echo "Accepted a stale backend ID" >&2
  exit 1
fi
printf 'elsewhere\n' >"$sandbox/region"
if rebind "$good" || [[ -s $sandbox/calls ]]; then
  echo "Accepted an invalid region" >&2
  exit 1
fi
echo 'PASS: clean environment, stale backend and invalid region'
