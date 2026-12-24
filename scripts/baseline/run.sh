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
  remote "$compose down -v --rmi local >/dev/null 2>&1; rm -rf $dir" || echo "stack not removed: check $host" >&2
  ssh -S "$sock" -O exit "$host" 2>/dev/null || true
}

ssh -M -S "$sock" -fN -L $web:localhost:$web -L $api:localhost:$api -L $db:localhost:$db "$host"
remote "test ! -e $dir" || { echo "$dir exists on $host: another run owns it" >&2; ssh -S "$sock" -O exit "$host"; exit 1; }
trap cleanup EXIT
remote "mkdir -p $dir"
git archive --format=tar "$commit" | remote "tar -xf - -C $dir"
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
      args: { NEXT_PUBLIC_APP_VERSION: "${VERSION}", NEXT_PUBLIC_APP_COMMIT: "${COMMIT}" }
EOF
remote "$compose up -d --build postgres backend frontend > build.log 2>&1" || { remote "tail -30 $dir/build.log"; exit 1; }
curl -sf --retry 60 --retry-delay 2 --retry-all-errors -o /dev/null http://localhost:$web/api/config

mkdir -p "$out"
BASE=http://localhost:$api DATABASE_URL="postgres://multica:$password@localhost:$db/multica?sslmode=disable" \
  node "$here/seed.mjs" "$out/seed.json"

# One line per screen: name width height
status=0
while read -r name width height; do
  node -e '
    const fs = require("fs");
    const [seed, base, width, height, out, cfg] = process.argv.slice(1);
    const s = JSON.parse(fs.readFileSync(seed));
    fs.writeFileSync(cfg, JSON.stringify({ ...s, base, width: +width, height: +height, out, ready: "text=Timeout added in the next push" }));
  ' "$out/seed.json" http://localhost:$web "$width" "$height" "$out/$name" "$out/$name.json"
  node "$here/capture.mjs" "$out/$name.json" || status=1
done <<'EOF'
issue-detail-1440 1440 2400
EOF
rm -f "$out/seed.json" "$out"/*.json  # both hold the sample login token
exit $status
