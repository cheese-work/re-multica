#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
sandbox=$(mktemp -d)
trap 'rm -f "$sandbox"/{podman,rebind.sh,region,run.sh}; rmdir "$sandbox"' EXIT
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
[[ $# == 2 && $1 == eu && $2 == "$(printf '%064d' 1)" ]]
printf 'rebind invoked the collector with its installed region and verified ID\n'
EOF
chmod +x "$sandbox/podman"
printf 'eu\n' >"$sandbox/region"
rebind() {
  env -i HOME="$sandbox" PATH="$sandbox:/usr/bin:/bin" bash "$sandbox/rebind.sh" "$@"
}
good=$(printf '%064d' 1)
stale=$(printf '%064d' 2)
[[ $(rebind "$good") == 'rebind invoked the collector with its installed region and verified ID' ]]
if rebind "$stale"; then
  echo "Accepted a stale backend ID" >&2
  exit 1
fi
printf 'elsewhere\n' >"$sandbox/region"
if rebind "$good"; then
  echo "Accepted an invalid region" >&2
  exit 1
fi
echo 'PASS: clean environment, stale backend and invalid region'
