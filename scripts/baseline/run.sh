#!/usr/bin/env bash
# Makes the Baseline captures of one commit on a throwaway stack, then removes the stack.
# Usage: BASELINE_HOST=user@docker-host scripts/baseline/run.sh <commit> <version> [out-dir]
#   version: what /health reports on the deployment, for example 0.17.2-20261224-2114
set -euo pipefail
commit=$(git rev-parse "$1^{commit}")
version=$2
out=${3:-/tmp/baseline/${commit:0:9}}
host=${BASELINE_HOST:?set BASELINE_HOST to an SSH host with Docker}
here=$(cd "$(dirname "$0")" && pwd)
dir=/tmp/baseline-stack
sock=/tmp/baseline-ssh-$$
web=13454 api=18454 db=15454
password=$(openssl rand -hex 12)

remote() { ssh -S "$sock" "$host" "$@"; }
compose="cd $dir && docker compose -p baseline --env-file stack.env -f docker-compose.selfhost.yml -f stack.yml"
cleanup() {
  # A failed teardown keeps the directory, so that it can be tried again.
  remote "{ [ ! -e $dir/build.log ] || { $compose down -v --rmi local >/dev/null 2>&1; }; } && rm -rf $dir" || echo "stack not removed: check $host" >&2
}
# The SSH tunnel always closes; BASELINE_KEEP=1 leaves the stack on the host.
stop() {
  [ -n "${BASELINE_KEEP:-}" ] || cleanup
  ssh -S "$sock" -O exit "$host" 2>/dev/null || true
}

# BASELINE_REUSE=1 captures again from a kept one.
# Screen names after the output directory limit the run to those screens.
ssh -M -S "$sock" -fN -L $web:localhost:$web -L $api:localhost:$api -L $db:localhost:$db "$host"
if [ -z "${BASELINE_REUSE:-}" ]; then
remote "test ! -e $dir" || { echo "$dir exists on $host: another run owns it" >&2; ssh -S "$sock" -O exit "$host"; exit 1; }
trap stop EXIT
# auto.mjs removes a leftover stack only when this says `job`.
remote "mkdir -p $dir && echo ${BASELINE_OWNER:-manual} > $dir/.baseline-owner"
git archive --format=tar "$commit" | remote "tar -xf - -C $dir"
# The fork section of /changelog, written as CD writes it. The GitHub token stays in the
# environment of this one command (the existing gh login), never on a command line.
entries=$(mktemp -d)/entries.json
for _ in 1 2 3; do # the fetch gives up after 3 minutes, which a busy Mac can pass
  GH_TOKEN=${GH_TOKEN:-$(gh auth token)} GITHUB_REPOSITORY=${GITHUB_REPOSITORY:-cheese-work/re-multica} \
    node "$here/../fork-changelog-fetch.mjs" --sha "$commit" --out "$entries"
  [ ! -s "$entries" ] || break
done
test -s "$entries" || { echo "no fork changelog entries: /changelog would differ from the deployment" >&2; exit 1; }
remote "mkdir -p $dir/apps/web/.fork-changelog && cat > $dir/apps/web/.fork-changelog/entries.json" < "$entries"
remote "cd $dir && umask 077 && cat > stack.env" <<EOF
JWT_SECRET=$(openssl rand -hex 32)
APP_ENV=development
MULTICA_DEV_VERIFICATION_CODE=000000
FRONTEND_ORIGIN=http://localhost:$web
MULTICA_APP_URL=http://localhost:$web
FRONTEND_PORT=$web
BACKEND_PORT=$api
POSTGRES_PASSWORD=$password
MULTICA_IMAGE_TAG=baseline
MULTICA_BACKEND_IMAGE=baseline-backend
MULTICA_WEB_IMAGE=baseline-web
FF_DASHBOARD_HISTORY_365D=true
VERSION=$version
COMMIT=$commit
BUILD_DATE=$(git show -s --format=%cI "$commit")
EOF
remote "cat > $dir/stack.yml" <<'EOF'
services:
  postgres:
    ports: ["127.0.0.1:15454:5432"]
  backend:
    build:
      context: .
      dockerfile: Dockerfile
      args: { VERSION: "${VERSION}", COMMIT: "${COMMIT}" }
  frontend:
    build:
      context: .
      dockerfile: Dockerfile.web
      args: { NEXT_PUBLIC_APP_VERSION: "${VERSION}", NEXT_PUBLIC_APP_COMMIT: "${COMMIT}", NEXT_PUBLIC_BUILD_DATE: "${BUILD_DATE}" }
EOF
remote "$compose up -d --build postgres backend frontend > build.log 2>&1" || { remote "tail -30 $dir/build.log"; exit 1; }
curl -sf --retry 60 --retry-delay 2 --retry-all-errors -o /dev/null http://localhost:$web/api/config

mkdir -p "$out"
BASE=http://localhost:$api DATABASE_URL="postgres://multica:$password@localhost:$db/multica?sslmode=disable" \
  node "$here/seed.mjs" "$out/seed.json"

else
  trap stop EXIT
fi

status=0
shift $(($# < 3 ? $# : 3))
for cfg in $(node "$here/screens.mjs" "$out/seed.json" http://localhost:$web "$out" "$@"); do
  echo "== ${cfg##*/}"
  # One retry: a slow first load over the tunnel is not a finding.
  node "$here/capture.mjs" "$cfg" > "${cfg%.json}.log" 2>&1 || node "$here/capture.mjs" "$cfg" > "${cfg%.json}.log" 2>&1 || status=1
  grep -E '"equalPercent"|Error' "${cfg%.json}.log" | head -2
  rm -f "$cfg" # holds the sample login token
done
[ -n "${BASELINE_KEEP:-}" ] || rm -f "$out/seed.json" # sample login token
exit $status
