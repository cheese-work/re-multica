#!/usr/bin/env bash
# Validate the GitHub Releases API response before switching install commands.
set -euo pipefail

if ! jq -e '
  . as $release
  | select(.draft == false and .prerelease == false)
  | select(.tag_name | test("^v[0-9]+\\.[0-9]+\\.[0-9]+-[0-9]{8}-[0-9]{4}$"))
  | (.tag_name | ltrimstr("v")) as $version
  | ["darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64"]
  | map("multica-cli-\($version)-\(.).tar.gz") + ["checksums.txt"]
  | . - [$release.assets[] | select(.state == "uploaded" and .size > 0) | .name]
  | length == 0
' >/dev/null; then
  printf '%s\n' 'The latest Re-Multica release must be a public stamped CLI release with all four archives and checksums.txt.' >&2
  exit 1
fi
