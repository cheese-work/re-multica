#!/usr/bin/env bash
set +x
set -euo pipefail
[[ $(hostname -s) == congvc-e5 && $(id -un) == congvc2 ]]
case "${1:-}" in
  us|eu) ;;
  *) echo 'PostHog region must be us or eu' >&2; exit 2 ;;
esac
token=$(cat)
if [[ ! $token =~ ^phc_[[:alnum:]_-]+$ ]]; then
  echo 'The E5 environment needs a valid PostHog project token' >&2
  exit 1
fi
# Suppress Podman's raw output, including any diagnostic containing input bytes.
if ! printf '%s' "$token" | podman secret create --label "multica.metrics.region=$1" multica-v2-posthog-metrics - >/dev/null 2>&1; then
  echo 'Could not create the dedicated Podman secret. Check for an existing secret.' >&2
  exit 1
fi
echo 'Dedicated PostHog secret stored'
