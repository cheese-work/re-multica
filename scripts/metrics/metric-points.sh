#!/bin/sh
# Daily metric_point job (RC-663), run on E5 by metric-points.timer. Extra args go to
# metric_points.py, e.g. --day 2026-12-19. No model calls.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
state=${METRICS_STATE:-$HOME/.local/state/metric-points}
umask 077
mkdir -p "$state/orca-mac"
if [ -n "${MULTICA_CLI_PATH:-}" ]; then
  cli=$MULTICA_CLI_PATH
else
  # Outside an agent run the CLI needs the named profile.
  cli=$state/multica
  printf '#!/bin/sh\nexec "$HOME/services/multica-upstream/bin/multica" --profile %s "$@"\n' \
    "${MULTICA_PROFILE:-upstream-e5}" >"$cli"
  chmod 700 "$cli"
fi
gh=${MULTICA_GH_PATH:-gh}
"$gh" api rate_limit >/dev/null || { echo "gh cannot read GitHub; nothing written" >&2; exit 1; }
ws=${METRICS_WORKSPACE_ID:-31c9f1e1-67b3-42e4-b3f0-f9e38612f0fc}
MULTICA_WORKSPACE_ID=$ws python3 "$here/v2_scorecard.py" collect --cli "$cli" \
  --gh "$gh" --out "$state/snapshot.json"
python3 "$here/metric_points.py" --snapshot "$state/snapshot.json" --workspace-id "$ws" \
  --orca-dir "$state/orca-mac" --apply "$@"
