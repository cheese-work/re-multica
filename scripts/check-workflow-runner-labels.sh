#!/usr/bin/env bash
set -euo pipefail

# Scan workflow text so labels in runner matrices, anchors and expressions are covered too.
pattern='(^|[^[:alnum:]_-])(cheese-x99[[:alnum:]_-]*|cd-gate|cooper-sandbox-publish)([^[:alnum:]_-]|$)|vars\.CD_(BUILD|DEPLOY)_RUNNER_LABEL'
if grep -inrE --include='*.yml' --include='*.yaml' "$pattern" .github/workflows; then
  echo '::error::Workflow references an X99 runner label or a legacy CD runner selector.' >&2
  exit 1
else
  status=$?
  if [[ $status != 1 ]]; then exit "$status"; fi
fi
