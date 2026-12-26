#!/usr/bin/env python3
"""Daily issue-estimate catch-up. Single writer; no model calls.
Preview: issue-estimate-batch.py PROJECT --rollout-start RFC3339
Apply:   issue-estimate-batch.py PROJECT --rollout-start RFC3339 --write
All reads and validation finish before writes. Each issue is one complete KV
write; a write failure exits nonzero with completed IDs for safe retry.
"""
import argparse
import copy
import datetime as dt
import importlib.util
import json
from pathlib import Path
import sys
import time

spec = importlib.util.spec_from_file_location("estimate", Path(__file__).with_name("issue-estimate.py"))
e = importlib.util.module_from_spec(spec)
spec.loader.exec_module(e)


def decode(metadata):
    value = metadata.get(e.KEY)
    if isinstance(value, str):
        value = json.loads(value)
    if value is not None:
        if not isinstance(value, dict) or value.get("version") != 1:
            raise ValueError("invalid existing forecast; refusing overwrite")
        if not isinstance(value.get("forecast"), dict) or not isinstance(value.get("actual", {}), dict):
            raise ValueError("invalid forecast/actual")
    return copy.deepcopy(value)


def plan(source, now, rollout_start):
    rows, stored = [], {}
    for raw in source:
        old = decode(raw.get("metadata") or {})
        row = e.normalize(raw)
        if row is not None:
            rows.append(row)
            stored[row["id"]] = old
    if len(stored) != len(rows):
        raise ValueError("duplicate issue")
    report, scored = e.replay(rows)
    changes, outcomes, weeks = [], [], {}
    for row, prediction in scored:
        old = stored[row["id"]]
        value = copy.deepcopy(old)
        if value is None:
            for metric in e.METRICS:
                if metric not in e.SHIPPED or not report["metrics"][metric]["pass"]:
                    prediction[metric] = dict(status="replay gate failed")
            value = dict(version=1, first_run=row["first"], recorded_at=now,
                         reconstructed=True, forecast=prediction, price="no price data")
        actual = value.setdefault("actual", {})
        for metric in e.METRICS:
            if actual.get(metric) is None:
                actual[metric] = row[metric]
        if value.get("done") is None:
            value["done"] = row["done"]
        if value != old:
            changes.append((row["id"], value))
        # First-run reconstruction uses only history before first_run. Include
        # fast issues completed between daily collections; exclude pre-rollout work.
        if row["done"] is not None and row["first"] >= rollout_start:
            pred = {m: value["forecast"].get(m, {}) for m in e.METRICS}
            outcomes.append((row, pred))
            week = dt.datetime.fromtimestamp(row["done"], dt.timezone.utc).strftime("%G-W%V")
            weeks.setdefault(week, []).append((row, pred))
    result = dict(agent_hours=e.summary(outcomes)["agent_hours"],
                  weekly={k: e.summary(v)["agent_hours"] for k, v in weeks.items()},
                  started=len(rows), selected=len(changes), rollout_start=rollout_start,
                  pre_rollout_excluded=True)
    return changes, result


def run(projects, rollout_start, write=False):
    source = e.collect(projects, metadata=True)
    changes, report = plan(source, time.time(), rollout_start)
    # Validate every encoded value before the first request can mutate anything.
    encoded = [(i, json.dumps(v, allow_nan=False)) for i, v in changes]
    completed = []
    for issue, value in encoded:
        if write:
            try:
                e.cli("issue", "metadata", "set", issue, "--key", e.KEY, "--value", value)
            except Exception as error:
                raise ValueError(json.dumps(dict(status="failed", failed_issue=issue,
                                                 completed=completed, error=str(error)))) from error
        completed.append(issue)
    return dict(status="applied" if write else "preview", issues=completed, **report)


def rollout_stamp(value):
    parsed = dt.datetime.fromisoformat(value.replace("Z", "+00:00"))
    if parsed.tzinfo is None:
        raise argparse.ArgumentTypeError("rollout start requires an explicit timezone")
    return parsed.timestamp()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("projects", nargs="+")
    parser.add_argument("--write", action="store_true")
    parser.add_argument("--rollout-start", required=True, type=rollout_stamp,
                        help="Fixed first-run cohort cutoff (RFC3339); reuse on every run")
    args = parser.parse_args()
    print(json.dumps(run(args.projects, args.rollout_start, args.write), indent=2, allow_nan=False))


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        sys.exit(str(error))
