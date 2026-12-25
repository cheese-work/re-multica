#!/usr/bin/env python3
"""Load the V1 daily totals (CSV, 17 Nov to 16 Dec 2026) into metric_point (RC-663). Empty means no data."""
import argparse
import csv
import os
import subprocess
import sys

import metric_points as mp

METRICS = ("merged_prs", "usd_per_merged_pr", "usd_per_merged_pr_lower_bound", "runs_per_merged_pr",
           "hours_start_to_merge", "wasted_usd_pct", "wasted_usd_pct_priced_only", "reverted_or_reopened_pct",
           "priced_coverage", "unmetered_runs", "pr_share")


def points(records):
    """{day: [(metric, maker, value, source)]} for the run-record maker rule."""
    by_day = {}
    for r in records:
        if r["maker_rule"] != "run-record":
            continue
        if r["day"] >= mp.MOVE_DAY:
            raise ValueError(f"{r['day']}: days from {mp.MOVE_DAY} on belong to the daily job")
        unknown = int(r["unknown_prs"])
        total = int(r["merged_prs"]) + unknown
        by_day[r["day"]] = [(m, "v1", float(r[m]) if r[m] else None, "v1") for m in METRICS] + [
            ("merged_prs", "unknown", unknown, "v1"),
            ("pr_share", "unknown", unknown / total if total else None, "v1")]
    return by_day


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("csv")
    ap.add_argument("--workspace-id", required=True)
    ap.add_argument("--apply", action="store_true", help="write to the database; otherwise print the SQL")
    ap.add_argument("--psql", default=os.environ.get("METRICS_PSQL"),
                    help="shell command that runs SQL from stdin (env METRICS_PSQL)")
    a = ap.parse_args(argv)
    if a.apply and not a.psql:
        sys.exit("--apply needs METRICS_PSQL or --psql; nothing written")
    with open(a.csv, newline="") as f:
        text = mp.sql(a.workspace_id, points(csv.DictReader(f)))
    if not a.apply:
        print(text, end="")
        return
    subprocess.run(a.psql, shell=True, input=text, text=True, check=True)


if __name__ == "__main__":
    main()
