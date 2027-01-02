#!/usr/bin/env python3
"""Import the latest scorecard/1 JSON block from an issue, without model or GitHub calls."""
import argparse
import datetime as dt
import json
import math
from contextlib import nullcontext
import os
import re
import subprocess
import uuid


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"duplicate key: {key}")
        result[key] = value
    return result


def points(description):
    blocks = re.findall(r"^```json[ \t]*\r?\n(.*?)^```[ \t]*$", description,
                        re.MULTILINE | re.DOTALL)
    if not blocks:
        raise ValueError("description has no JSON block")
    data = json.loads(blocks[-1], object_pairs_hook=unique_object)
    if not isinstance(data, dict) or data.get("schema") != "scorecard/1":
        raise ValueError("last JSON block must have schema scorecard/1")
    rows, periods = [], []
    for period in ("days", "weeks"):
        if not isinstance(data.get(period), dict):
            raise ValueError(f"{period} must be an object")
        scope = "scorecard_" + period
        for day, metrics in data[period].items():
            if str(dt.date.fromisoformat(day)) != day or not isinstance(metrics, dict):
                raise ValueError("expected canonical date and flat metrics object")
            periods.append((scope, day))
            for metric, value in metrics.items():
                if not re.fullmatch(r"[a-z][a-z0-9_]{0,99}", metric):
                    raise ValueError("invalid metric key")
                if value is not None and (type(value) not in (int, float) or not math.isfinite(value)):
                    raise ValueError(f"{metric}: expected finite number or null")
                rows.append((metric, scope, day, value))
    return rows, periods


def sql(workspace_id, rows, periods):
    ws = str(uuid.UUID(workspace_id))
    # Only these scopes belong to this importer. Maker rows are never touched.
    out = ["\\set ON_ERROR_STOP on", "BEGIN;",
           "SELECT pg_advisory_xact_lock(hashtextextended('scorecard/1:' || '" + ws + "', 0));",
           "CREATE TEMP TABLE scorecard_import (LIKE metric_point) ON COMMIT DROP;"]
    rows = [row for row in rows if row[0] != "ui_approval_cards_without_current_page_14d" or row[1] != "scorecard_days"]
    if rows:
        values = ",\n".join(
            f"('{ws}','{metric}','{scope}','workspace','{day}',"
            f"{'NULL' if value is None else repr(float(value))},'scorecard/1')"
            for metric, scope, day, value in rows)
        out.append("INSERT INTO scorecard_import VALUES " + values + ";")
    days = ",".join(f"('{day}'::date)" for scope, day in periods if scope == "scorecard_days")
    if days:
        out.append(f"""
INSERT INTO scorecard_import
SELECT '{ws}', 'ui_approval_cards_without_current_page_14d', 'scorecard_days', 'workspace',
       day, count(c.id), 'scorecard/1'
FROM (VALUES {days}) AS snapshot(day)
LEFT JOIN comment c ON c.workspace_id = '{ws}'
    AND c.created_at >= ((day - 13)::timestamp AT TIME ZONE 'Asia/Ho_Chi_Minh')
    AND c.created_at < ((day + 1)::timestamp AT TIME ZONE 'Asia/Ho_Chi_Minh')
    AND (c.question->>'gate' = 'preview' OR c.question->>'decision_kind' = 'gate2_preview')
    AND COALESCE(c.question #>> '{{ui_comparison,new_page}}', '') <> 'true'
    AND COALESCE(c.question #>> '{{ui_comparison,current_page,screenshot}}', '') = ''
GROUP BY day;
""")
    if periods:
        selected = ",".join(f"('{scope}','{day}'::date)" for scope, day in periods)
        out.append(f"DELETE FROM metric_point p WHERE p.workspace_id = '{ws}' "
                   "AND p.source = 'scorecard/1' AND p.scope_id = 'workspace' "
                   f"AND (p.scope_type, p.at) IN ({selected}) "
                   "AND NOT EXISTS (SELECT 1 FROM scorecard_import s WHERE "
                   "s.metric = p.metric AND s.scope_type = p.scope_type AND s.at = p.at);")
    columns = "workspace_id, metric, scope_type, scope_id, at, value, source"
    out.append(f"INSERT INTO metric_point ({columns}, updated_at) SELECT {columns}, now() FROM scorecard_import "
               "ON CONFLICT (workspace_id, metric, scope_type, scope_id, at) DO UPDATE "
               "SET value = EXCLUDED.value, source = EXCLUDED.source, updated_at = now() "
               "WHERE (metric_point.value, metric_point.source) "
               "IS DISTINCT FROM (EXCLUDED.value, EXCLUDED.source);")
    out.append("COMMIT;")
    return "\n".join(out) + "\n"


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--issue", required=True)
    ap.add_argument("--workspace-id", required=True)
    ap.add_argument("--cli", default=os.environ.get("MULTICA_CLI_PATH", "multica"))
    ap.add_argument("--profile", default=os.environ.get("METRICS_CLI_PROFILE"))
    ap.add_argument("--psql", default=os.environ.get("METRICS_PSQL"))
    ap.add_argument("--apply", action="store_true")
    args = ap.parse_args()
    if args.apply and not args.psql:
        ap.error("--apply needs --psql or METRICS_PSQL")
    cli = [args.cli] + (["--profile", args.profile] if args.profile else [])
    # Serialize collection and writes so a delayed earlier read cannot win.
    import fcntl
    lock_dir = os.environ.get("METRICS_STATE", os.path.expanduser("~/.local/state/metric-points"))
    if args.apply:
        os.makedirs(lock_dir, mode=0o700, exist_ok=True)
    with (open(os.path.join(lock_dir, "scorecard.lock"), "w") if args.apply else nullcontext()) as lock:
        if lock is not None:
            fcntl.flock(lock, fcntl.LOCK_EX)
        result = subprocess.run(cli + ["--workspace-id", args.workspace_id, "issue", "get", args.issue,
                                       "--fields", "description", "--compact", "--output", "json"],
                                check=True, text=True, capture_output=True)
        rows, periods = points(json.loads(result.stdout)["description"])
        statement = sql(args.workspace_id, rows, periods)
        if args.apply:
            subprocess.run(args.psql, shell=True, input=statement, text=True, check=True)
        else:
            print(statement, end="")


if __name__ == "__main__":
    main()
