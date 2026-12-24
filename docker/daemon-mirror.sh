#!/bin/sh
# Writes the daemon release mirror that the backend image carries: the CLI of
# this same commit for each machine target, plus the manifest that pins them.
# Run from server/ during the image build, so every deploy and every rollback of
# the server moves the mirror with it.
#
# Usage: daemon-mirror.sh OUT_DIR SOURCE VERSION COMMIT DATE
set -eu
out=$1 source=$2 version=$3 commit=$4 date=$5
short="$(printf %.7s "$commit")"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$out"
assets=""
for target in linux/amd64 darwin/arm64; do
  os=${target%/*} arch=${target#*/}
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build \
    -ldflags "-s -w -X main.version=${version} -X main.commit=${short} -X main.buildCommit=${commit} -X main.date=${date}" \
    -o "$work/multica" ./cmd/multica
  name="multica-${os}-${arch}.tar.gz"
  tar -C "$work" -czf "$out/$name" multica
  sum="$(sha256sum "$out/$name" | cut -d' ' -f1)"
  assets="${assets}${assets:+,}{\"os\":\"$os\",\"arch\":\"$arch\",\"name\":\"$name\",\"sha256\":\"$sum\"}"
done
printf '{"version":"%s","source":"%s","assets":[%s]}\n' "$version" "$source" "$assets" >"$out/manifest.json"
