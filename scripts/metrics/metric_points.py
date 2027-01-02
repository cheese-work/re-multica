#!/usr/bin/env python3
"""Daily metric_point rows from an rc146 snapshot (RC-663). No model calls. None means "no data"."""
import argparse
import datetime as dt
import json
import os
import statistics
import subprocess
import sys
import uuid

import v2_scorecard as sc

MAKERS = ("v1", "v2", "orca", "unknown")
MOVE_DAY = "2026-12-17"  # earlier days hold V1 totals from import_v1.py
FOLLOW_UP = dt.timedelta(days=7)
HERE = os.path.dirname(os.path.abspath(__file__))


def never_ran(r):
    """Only a run that never started is known to cost nothing when it has no usage."""
    return r["pricing"] == "unmetered" and not r.get("started_at")


def priced(runs):
    """(priced USD, full, share of priced tokens). A started run without usage has an unknown cost."""
    runs = list(runs)
    cov = sc.coverage(runs)["token_coverage"]
    full = bool(runs) and all(r["pricing"] == "priced" or never_ran(r) for r in runs)
    return sum(r["usd"] for r in runs), full, cov


def start_hours(model, pr):
    starts = [sc.parse_ts(c["at"]) for i in pr["issue_ids"] for c in model.issues.get(i, {}).get("status_changes", [])
              if c.get("to") == "in_progress"]
    starts += [sc.parse_ts(r.get("started_at")) for r in pr["runs"] if r.get("started_at")]
    starts = [s for s in starts if s <= pr["merged_at"]]
    return (pr["merged_at"] - min(starts)).total_seconds() / 3600 if starts else None


def undone(model, pr, reverted):
    """Reverted or reopened within FOLLOW_UP of the merge, so old and new days compare."""
    end = pr["merged_at"] + FOLLOW_UP
    return any(at <= end for at in reverted.get(pr["key"], [])) or any(
        c.get("from") in sc.DONE_STATUSES and c.get("to") not in sc.DONE_STATUSES
        and pr["merged_at"] < sc.parse_ts(c["at"]) <= end
        for i in pr["issue_ids"] for c in model.issues.get(i, {}).get("status_changes", []))


def points(model, day, orca=None):
    """[(metric, maker, value, source)] for one ICT day."""
    start = dt.datetime.fromisoformat(day).replace(tzinfo=sc.ICT)
    end = start + dt.timedelta(days=1)
    merged = [p for p in model.prs.values() if p["delivery"] == "default" and p["merged_at"]
              and start <= p["merged_at"] < end]
    reverted = {}
    for g in model.snap["github_prs"].values():
        if g.get("merged_at") and g.get("base_ref") == g.get("default_branch"):
            for k in g.get("reverts", []):
                reverted.setdefault(k, []).append(sc.parse_ts(g["merged_at"]))
    out = []
    for maker in MAKERS:
        prs = [p for p in merged if p["gh"].get("maker", "unknown") == maker]
        n = len(prs)
        runs = {r["id"]: r for p in prs for r in p["runs"]}
        # Every run in this workspace is a V2 run, so waste by maker exists only for V2.
        day_runs = [r for r in model.runs if maker == "v2" and r["terminal"] and r["t"] and start <= r["t"] < end]
        usd, full, cov = priced(runs.values())
        day_usd, day_full, _ = priced(day_runs)
        hours = [h for h in (start_hours(model, p) for p in prs) if h is not None]
        # Only V2's token records are here: another maker's review runs are not its cost.
        here = maker == "v2"
        usd_pr = usd / n if here and full else None
        bound = usd / n if here and not full and cov else None
        runs_pr = len(runs) / n if here and runs else None
        ratio = (100 * sum(r["usd"] for r in day_runs if r["status"] in sc.WASTED) / day_usd
                 if day_usd else None)
        unknown = [r for r in day_runs if r["status"] in sc.WASTED and not never_ran(r)]
        if unknown and not any(r["pricing"] in ("priced", "partial") for r in unknown):
            ratio = None  # waste happened and none of it has a price: not 0%
        waste, waste_part = (ratio, None) if day_full else (None, ratio)
        cost_source = "v1" if maker == "v1" else "v2-scorecard"
        if maker == "orca":
            cost_source, o = "orca-mac", orca or {}
            prs_o, usd_o, bad = o.get("merged_prs"), o.get("usd"), o.get("wasted_usd")
            usd_pr = usd_o / prs_o if prs_o and usd_o is not None else None
            runs_pr = o["runs"] / prs_o if prs_o and o.get("runs") is not None else None
            waste, waste_part = (100 * bad / usd_o if usd_o and bad is not None else None), None
        for metric, value in (("usd_per_merged_pr", usd_pr), ("usd_per_merged_pr_lower_bound", bound),
                              ("runs_per_merged_pr", runs_pr), ("wasted_usd_pct", waste),
                              ("wasted_usd_pct_priced_only", waste_part)):
            out.append((metric, maker, value, cost_source))
        for metric, value in (
                ("hours_start_to_merge", statistics.median(hours) if hours else None),
                ("reverted_or_reopened_pct", 100 * sum(undone(model, p, reverted) for p in prs) / n if n else None),
                ("priced_coverage", cov if here else None),
                ("unmetered_runs", sum(r["pricing"] == "unmetered" for r in runs.values()) if here else None),
                ("merged_prs", n), ("pr_share", n / len(merged) if merged else None)):
            out.append((metric, maker, value, "v2-scorecard"))
    return out


def sql(workspace_id, by_day):
    ws = str(uuid.UUID(workspace_id))
    rows = ",\n".join(
        f"('{ws}','{metric}','maker','{maker}','{dt.date.fromisoformat(day)}',"
        f"{'NULL' if value is None else repr(float(value))},'{source}',now())"
        for day, pts in sorted(by_day.items()) for metric, maker, value, source in pts)
    return ("\\set ON_ERROR_STOP on\n"  # plain psql exits 0 on an SQL error
            "INSERT INTO metric_point (workspace_id, metric, scope_type, scope_id, at, value, source, updated_at) VALUES\n"
            f"{rows}\nON CONFLICT (workspace_id, metric, scope_type, scope_id, at) DO UPDATE "
            "SET value = EXCLUDED.value, source = EXCLUDED.source, updated_at = now();\n")


def orca_totals(directory, day):
    """orca-mac daily file; absent means no data. Format: README.md."""
    path = os.path.join(directory or "", f"orca-mac-{day}.json")
    if not directory or not os.path.exists(path):
        return None
    with open(path) as f:
        data = json.load(f)
    if data.get("schema") != "orca-mac/1" or data.get("date") != day:
        raise ValueError(f"{path}: expected schema orca-mac/1 and date {day}")
    return data


def default_days(today):
    """The days whose follow-up window is still open, never reaching into V1 days."""
    days = (str(today - dt.timedelta(days=n)) for n in range(FOLLOW_UP.days, -1, -1))
    return [d for d in days if d >= MOVE_DAY]


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--snapshot", required=True)
    ap.add_argument("--workspace-id", required=True)
    ap.add_argument("--pricing", default=os.path.join(HERE, "pricing", "model_prices.json"))
    ap.add_argument("--day", action="append", type=lambda d: str(dt.date.fromisoformat(d)),
                    help="ICT date, repeatable (default: the last 8 days)")
    ap.add_argument("--orca-dir")
    ap.add_argument("--apply", action="store_true", help="write to the database; otherwise print the SQL")
    ap.add_argument("--psql", default=os.environ.get("METRICS_PSQL"),
                    help="shell command that runs SQL from stdin (env METRICS_PSQL)")
    a = ap.parse_args(argv)
    if any(d < MOVE_DAY for d in a.day or []):
        sys.exit(f"days before {MOVE_DAY} hold V1 totals (import_v1.py); nothing written")
    if a.apply and not a.psql:
        sys.exit("--apply needs METRICS_PSQL or --psql; nothing written")
    with open(a.snapshot) as f:
        snap = json.load(f)
    # A PR GitHub did not answer for drops out of the day: never overwrite stored values with that.
    # A 404 is only harmless for a PR Multica never saw merge: a token without access also gets one.
    merged = {p["key"] for i in snap.get("issues", []) for p in i.get("prs", []) if p.get("merged_at")}
    failed = sorted(k for k, g in snap.get("github_prs", {}).items()
                    if "error" in g and ("404" not in g["error"] or k in merged))
    if failed:
        sys.exit(f"GitHub read failed for {len(failed)} PRs (first: {failed[0]}); nothing written")
    model = sc.Model(snap, sc.Pricing.load(a.pricing))
    today = model.asof.astimezone(sc.ICT).date()
    days = a.day or default_days(today)
    by_day = {d: points(model, d, orca_totals(a.orca_dir, d)) for d in days}
    text = sql(a.workspace_id, by_day)
    if not a.apply:
        print(text, end="")
        return
    subprocess.run(a.psql, shell=True, input=text, text=True, check=True)
    print(f"wrote {sum(map(len, by_day.values()))} rows for {', '.join(sorted(by_day))}")


if __name__ == "__main__":
    main()
