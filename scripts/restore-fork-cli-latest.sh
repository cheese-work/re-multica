#!/usr/bin/env bash
set -euo pipefail

validator="$(dirname "$0")/check-fork-cli-release.sh"
releases="repos/${GH_REPO:?}/releases"
latest="$(gh api "$releases/latest")"
if bash "$validator" >/dev/null 2>&1 <<<"$latest"; then
  exit 0
fi

candidates="$(gh api --paginate "$releases?per_page=100" --jq '.[] | @json')"
while IFS= read -r release; do
  bash "$validator" >/dev/null 2>&1 <<<"$release" || continue
  # A valid CLI may have been promoted while we were reading the history.
  latest="$(gh api "$releases/latest")"
  if ! bash "$validator" >/dev/null 2>&1 <<<"$latest"; then
    tag="$(jq -r '.tag_name' <<<"$release")"
    gh release edit "$tag" --latest
  fi
  exit 0
done <<<"$candidates"

echo "No complete fork CLI release found; GitHub Latest was left unchanged." >&2
exit 1
