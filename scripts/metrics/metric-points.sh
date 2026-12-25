#!/bin/sh
# Daily metric_point job (RC-663), run by metric-points.timer. Extra args go to
# metric_points.py, e.g. --day 2026-12-19. No model calls.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
state=${METRICS_STATE:-$HOME/.local/state/metric-points}
umask 077
mkdir -p "$state/orca-mac"
ws=${METRICS_WORKSPACE_ID:?set the workspace ID}
: "${METRICS_PSQL:?set the command that runs SQL from stdin}"
cli=${MULTICA_CLI_PATH:-multica}
if [ -n "${METRICS_CLI_PROFILE:-}" ]; then
  # Outside an agent run the CLI may need a named profile.
  printf '#!/bin/sh\nexec "%s" --profile "%s" "$@"\n' "$cli" "$METRICS_CLI_PROFILE" >"$state/multica"
  chmod 700 "$state/multica"
  cli=$state/multica
fi
gh=${MULTICA_GH_PATH:-gh}
"$gh" api rate_limit >/dev/null || { echo "gh cannot read GitHub; nothing written" >&2; exit 1; }
MULTICA_WORKSPACE_ID=$ws python3 "$here/v2_scorecard.py" collect --cli "$cli" \
  --gh "$gh" --out "$state/snapshot.json"
python3 "$here/metric_points.py" --snapshot "$state/snapshot.json" --workspace-id "$ws" \
  --orca-dir "$state/orca-mac" --apply "$@"
