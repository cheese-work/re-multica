#!/usr/bin/env bash

set -euo pipefail

# The runner administrator may configure a host-owned launcher that admits a
# complete foreground command. Keep the standard GitHub Bash options either way.
if [[ -n "${CD_ACTIVITY_LAUNCHER:-}" ]]; then
  if [[ "$CD_ACTIVITY_LAUNCHER" != /* || ! -f "$CD_ACTIVITY_LAUNCHER" || ! -x "$CD_ACTIVITY_LAUNCHER" ]]; then
    echo '::error::CD_ACTIVITY_LAUNCHER must name a host-installed executable by absolute path' >&2
    exit 2
  fi
  exec "$CD_ACTIVITY_LAUNCHER" bash --noprofile --norc -eo pipefail "$@"
fi
if [[ "${CD_ACTIVITY_REQUIRED:-}" == true ]]; then
  echo '::error::The runner must configure CD_ACTIVITY_LAUNCHER before this job can run' >&2
  exit 2
fi
exec bash --noprofile --norc -eo pipefail "$@"
