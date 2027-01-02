#!/usr/bin/env bash
set -euo pipefail
umask 077

repo=$(git rev-parse --show-toplevel)
cd "$repo"
mode=${1:-}
if [[ $mode != build ]]; then
  port=${MULTICA_PORT:-}
  [[ ${MULTICA_ENVIRONMENT:-} == preview && $port =~ ^[1-9][0-9]{3,4}$ && $port -le 65526 ]] ||
    { echo "Run this environment with multica env start preview." >&2; exit 2; }
  state=$(git rev-parse --path-format=absolute --git-path "multica-preview/$port")
  if [[ $mode == share-code ]]; then
    [[ $# == 2 && -f $2 && -f $state/code ]] ||
      { echo "Use the active preview port and an operator-approved recipient's RSA public PEM key." >&2; exit 2; }
    exec openssl pkeyutl -encrypt -pubin -inkey "$2" -in "$state/code" \
      -pkeyopt rsa_padding_mode:oaep -pkeyopt rsa_oaep_md:sha256
  fi
  mkdir -p -- "$(dirname "$state")"
  exec 9>"$state.lock"
  if [[ $mode == approve-phone ]]; then
    [[ $# == 2 && $2 =~ ^[a-f0-9]{32}$ ]] ||
      { echo "Supply the request ID displayed by the tester's browser." >&2; exit 2; }
    flock 9
    [[ -f $state/code ]] || { echo "No active preview at this port." >&2; exit 2; }
    touch -- "$state/phone-$2"
    echo "Request approved. Ask the tester to check approval in their browser."
    exit
  fi
fi

cleanup() (
  flock 9 || exit
  [[ -f $state/instance ]] || exit 0
  [[ ${1:-} != expired || $(find "$state" -maxdepth 0 -mmin +120 -print) ]] || exit 0
  read -r instance < "$state/instance"
  [[ $instance =~ ^multica-preview-[a-f0-9]{32}$ ]] || exit 1
  podman pod rm --force --ignore --time 5 "$instance" >/dev/null || exit
  rm -rf -- "$state"
)

case "$mode" in
  stop) cleanup; exit ;;
  build|start) ;;
  *) echo "Usage: $0 {build|start|stop|approve-phone <request-id>|share-code <recipient-public.pem>}" >&2; exit 2 ;;
esac

sha=$(git rev-parse HEAD)
date=$(git show -s --format=%cI "$sha")
git diff --quiet "$sha" -- apps/web/package.json scripts/cd-qualify.mjs ||
  { echo "Commit the version inputs before starting a preview." >&2; exit 1; }
version=$(COMMIT_DATE="$date" node scripts/cd-qualify.mjs stamp apps/web/package.json)
api_image="localhost/multica-preview-api:sha-$sha"
web_image="localhost/multica-preview-web:sha-$sha"

build_images() (
  builder=${PREVIEW_IMAGE_BUILDER:-podman}
  [[ $builder == podman || $builder == docker ]] || exit 2
  context=$(mktemp -d)
  trap 'rm -rf -- "$context"' EXIT
  git archive "$sha" | tar -x -C "$context"
  labels=(--label "org.opencontainers.image.version=$version" --label "org.opencontainers.image.revision=$sha")
  "$builder" build "${labels[@]}" --tag "$api_image" --file "$context/Dockerfile" \
    --build-arg "VERSION=$version" --build-arg "COMMIT=$sha" --build-arg "DATE=$date" "$context"
  "$builder" build "${labels[@]}" --tag "$web_image" --file "$context/Dockerfile.web" \
    --build-arg "NEXT_PUBLIC_APP_VERSION=$version" --build-arg "NEXT_PUBLIC_APP_COMMIT=$sha" \
    --build-arg "NEXT_PUBLIC_BUILD_DATE=$date" "$context"
)
if [[ $mode == build ]]; then
  build_images
  printf '%s\n' "$api_image" "$web_image"
  exit
fi

[[ $(podman info --format '{{.Host.Security.Rootless}}') == true ]] ||
  { echo "The preview requires rootless Podman." >&2; exit 1; }
for image in "$api_image" "$web_image"; do
  labels=$(podman image inspect --format '{{index .Labels "org.opencontainers.image.revision"}} {{index .Labels "org.opencontainers.image.version"}}' "$image" 2>/dev/null) || labels=
  if [[ $labels != "$sha $version" ]]; then
    echo "Load the verified preview-images artifact for $sha ($version). Image missing or mismatched: $image" >&2
    exit 1
  fi
done

read -r dns ip < <(tailscale status --json | jq -er '
  select(.BackendState == "Running") | .Self |
  [(.DNSName | rtrimstr(".")), (.TailscaleIPs[] | select(test("^100\\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\\.")))] | @tsv')
[[ $dns == *.ts.net && -n $ip ]] || { echo "Tailscale DNS and IPv4 are required." >&2; exit 1; }
origin="http://$ip:$port"
web_port=$((port + 1))
api_port=$((port + 2))

for old in "${state%/*}"/[1-9][0-9][0-9][0-9]{,[0-9]}; do
  [[ -d $old && ! -L $old ]] || continue
  (state=$old; exec 9>"$state.lock"; cleanup expired)
done
flock 9
mkdir -- "$state"
instance="multica-preview-$(openssl rand -hex 16)"
printf '%s\n' "$instance" > "$state/instance"
trap cleanup EXIT
trap 'exit 143' TERM INT
password=$(openssl rand -hex 24)
printf '%06d\n' "$((16#$(openssl rand -hex 3) % 1000000))" > "$state/code"
cat > "$state/api.env" <<ENV
APP_ENV=development
PORT=8080
DATABASE_URL=postgres://preview:$password@127.0.0.1:5432/preview?sslmode=disable
JWT_SECRET=$(openssl rand -hex 32)
MULTICA_VERIFICATION_CODE_SECRET=$(openssl rand -hex 32)
MULTICA_DEV_VERIFICATION_CODE=$(cat "$state/code")
ACCESS_ALLOWED_EMAILS=*@example.test
FRONTEND_ORIGIN=$origin
MULTICA_APP_URL=$origin
LOCAL_UPLOAD_BASE_URL=$origin
AUTH_TOKEN_TTL=2h
DO_NOT_TRACK=true
ENV
printf '%s\n' "POSTGRES_PASSWORD=$password" > "$state/db.env"

podman pod create --exit-policy stop --name "$instance" \
  --publish "127.0.0.1:$web_port:3000" --publish "127.0.0.1:$api_port:8080" >/dev/null
run() { podman run --detach --rm --timeout 7200 --pod "$instance" "$@" >/dev/null; }
run --name "$instance-db" --env-file "$state/db.env" --env POSTGRES_DB=preview --env POSTGRES_USER=preview \
  --tmpfs /var/lib/postgresql/data:rw,size=512m docker.io/pgvector/pgvector:pg17
run --name "$instance-api" --env-file "$state/api.env" --tmpfs /app/data/uploads:rw,size=128m "$api_image"
run --name "$instance-web" --env REMOTE_API_URL=http://127.0.0.1:8080 "$web_image"
rm -f -- "$state/api.env" "$state/db.env"
flock -u 9

ready() {
  curl -fsS --max-time 3 "http://127.0.0.1:$web_port/health" 2>/dev/null |
    jq -e --arg version "$version" --arg sha "$sha" '.version == $version and .commit == $sha' >/dev/null &&
    curl -fsS --max-time 3 -o /dev/null "http://127.0.0.1:$web_port/login" 2>/dev/null
}
for ((attempt = 0; attempt < 90; attempt++)); do
  if ready; then break; fi
  sleep 2
done
if ((attempt == 90)); then
  echo "Exact-build readiness failed. Check the pod's API and web containers before retrying." >&2
  exit 1
fi
printf 'Preview %s (%s). Sign-in code file (operator only): %s/code\n' "$version" "$sha" "$state"
printf 'Share with an approved tester: MULTICA_ENVIRONMENT=preview MULTICA_PORT=%s bash scripts/preview-environment.sh share-code recipient-public.pem > preview-code.enc\n' "$port"
printf 'Approve a known tester’s browser request: MULTICA_ENVIRONMENT=preview MULTICA_PORT=%s bash scripts/preview-environment.sh approve-phone REQUEST_ID\n' "$port"
node scripts/preview-gateway.mjs "$port" "$web_port" "$api_port" "$dns" "$ip" "$$" "$((7200 - SECONDS))" "$state" 9>&- &
wait "$!"
