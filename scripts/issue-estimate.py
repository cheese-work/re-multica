#!/usr/bin/env python3
"""Issue time ranges, no model or schedule. Python standard library only.

collect PROJECT [PROJECT ...] > source.json
replay source.json > replay.json
record source.json ISSUE --write   # explicit metadata opt-in, single owner
Weekly scores are in replay output. Capture at first run and again after done.
An existing forecast is immutable; retries only refresh its actual outcome.
"""
import argparse
import concurrent.futures
import datetime as dt
import json
import math
import os
import statistics
import subprocess
import sys

METRICS = ("agent_hours", "elapsed_hours")
KEY = "time_estimate_v1"
SHIPPED = ("agent_hours",)  # elapsed failed the initial independent replay gate


def stamp(value):
    return dt.datetime.fromisoformat(value.replace("Z", "+00:00")).timestamp()


def quantile(values, p):
    return sorted(values)[max(0, math.ceil(len(values)*p)-1)]


def normalize(raw):
    runs = [r for r in raw["runs"] if r.get("started_at")]
    if not runs:
        return None
    first = min(stamp(r["started_at"]) for r in runs)
    dones = [stamp(e["at"]) for e in raw["events"] if e["to"] == "done"]
    done = min(dones) if dones else None  # first completion; reopened work is separate
    if done is not None and done < first:
        return None
    active = None
    if done is not None:
        intervals = []
        for r in runs:
            start = stamp(r["started_at"])
            if start >= done:
                continue
            if not r.get("completed_at"):
                break  # unknown duration must not become zero
            end = stamp(r["completed_at"])
            if end < start:
                raise ValueError("run ends before start")
            intervals.append((start, min(end, done)))
        else:
            end, seconds = first, 0
            for a, b in sorted(intervals):
                seconds += max(0, b-max(a, end))
                end = max(end, b)
            active = seconds/3600
    return dict(id=raw["id"], project_id=raw["project_id"], first=first, done=done,
                elapsed_hours=(done-first)/3600 if done is not None else None,
                agent_hours=active)


def forecast(target, rows, scored):
    result = {}
    for metric in METRICS:
        past = sorted((r for r in rows if r["project_id"] == target["project_id"]
                       and r["id"] != target["id"] and r["done"] is not None
                       and r["done"] < target["first"] and r[metric] is not None),
                      key=lambda r: (r["done"], r["id"]))[-40:]
        if len(past) < 20:
            result[metric] = dict(status="not enough data", n=len(past))
            continue
        values = [r[metric] for r in past]
        median = quantile(values, .5)
        misses = sorted(((r, p) for r, p in scored if r["done"] is not None
                         and r["done"] < target["first"]
                         and r["project_id"] == target["project_id"]
                         and r[metric] is not None and p[metric].get("base", 0) > 0),
                        key=lambda pair: (pair[0]["done"], pair[0]["id"]))[-40:]
        ratios = [r[metric]/p[metric]["base"] for r, p in misses]
        p50, p80 = median, quantile(values, .8)
        if len(ratios) >= 20:
            p50, p80 = median*quantile(ratios, .5), median*quantile(ratios, .8)
        result[metric] = dict(status="estimated", n=len(past), base=median, p50=p50,
                              p80=max(p50, p80), unit="hours")
    return result


def summary(scored):
    result = {}
    for m in METRICS:
        pairs = [(r[m], p[m]) for r, p in scored if r["done"] is not None
                 and r[m] is not None and "p50" in p[m]]
        n = len(pairs)
        coverage = sum(v <= p["p80"] for v, p in pairs)/n if n else None
        factors = [max(v/p["p50"], p["p50"]/v) for v, p in pairs
                   if v > 0 and p["p50"] > 0]
        result[m] = dict(n=n, p50_coverage=sum(v <= p["p50"] for v, p in pairs)/n if n else None,
                         p80_coverage=coverage, median_miss_factor=statistics.median(factors) if factors else None,
                         median_absolute_error_hours=statistics.median([abs(v-p["p50"]) for v, p in pairs]) if n else None,
                         **{"pass": n >= 20 and .7 <= coverage <= .9})
    return result


def replay(rows):
    scored = []
    for row in sorted(rows, key=lambda r: (r["first"], r["id"])):
        scored.append((row, forecast(row, rows, scored)))
    weeks = {}
    for r, p in scored:
        if r["done"] is not None:
            week = dt.datetime.fromtimestamp(r["done"], dt.timezone.utc).strftime("%G-W%V")
            weeks.setdefault(week, []).append((r, p))
    return dict(version=1, metrics=summary(scored), open=sum(r["done"] is None for r in rows),
                weekly={k: summary(v) for k, v in weeks.items()},
                price="no price data"), scored


def cli(*args):
    exe = os.environ.get("MULTICA_CLI_PATH")
    if not exe:
        raise ValueError("MULTICA_CLI_PATH required")
    p = subprocess.run([exe, *args, "--output", "json"], capture_output=True, text=True, timeout=60)
    if p.returncode or "truncat" in p.stderr.lower():
        raise ValueError("CLI failed or truncated: " + p.stderr)
    return json.loads(p.stdout)


def collect(projects, metadata=False):
    issues = {}
    for project in projects:
        offset = 0
        while True:
            page = cli("issue", "list", "--project", project, "--include-closed", "--limit", "100",
                       "--offset", str(offset), "--fields", "id,project_id,metadata" if metadata else "id,project_id")
            batch = page["issues"]
            if any(i["id"] in issues for i in batch):
                raise ValueError("duplicate page; retry collection")
            issues.update((i["id"], i) for i in batch)
            if not page["has_more"]:
                break
            if not batch:
                raise ValueError("empty incomplete page")
            offset += len(batch)

    def read(issue):
        runs = cli("issue", "runs", issue["id"])
        events = cli("issue", "timeline", issue["id"], "--action", "status_changed")
        return dict(**issue, runs=[{k: r.get(k) for k in ("started_at", "completed_at")} for r in runs],
                    events=[dict(at=e["created_at"], to=e["details"]["to"]) for e in events])

    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
        return list(pool.map(read, issues.values()))


def record(rows, issue, write):
    target = next(r for r in rows if r["id"] == issue)
    report, scored = replay(rows)
    metadata = cli("issue", "metadata", "list", issue)
    old = metadata.get(KEY)
    if isinstance(old, str):
        old = json.loads(old)  # CLI metadata stores composite JSON as a string
    if old is not None and (not isinstance(old, dict) or old.get("version") != 1):
        raise ValueError("invalid existing forecast; refusing overwrite")
    if old is None:
        estimate = next(p for r, p in scored if r["id"] == issue)
        # Gate each dimension independently; unavailable ranges stay unavailable.
        for metric in METRICS:
            if metric not in SHIPPED or not report["metrics"][metric]["pass"]:
                estimate[metric] = dict(status="replay gate failed")
        old = dict(version=1, first_run=target["first"], reconstructed=True,
                   forecast=estimate, price="no price data")
    actual = old.setdefault("actual", {})
    for metric in METRICS:
        if actual.get(metric) is None:
            actual[metric] = target[metric]
    if old.get("done") is None:
        old["done"] = target["done"]
    if write:
        cli("issue", "metadata", "set", issue, "--key", KEY, "--value", json.dumps(old))
    return old


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    c = sub.add_parser("collect")
    c.add_argument("projects", nargs="+")
    r = sub.add_parser("replay")
    r.add_argument("source")
    w = sub.add_parser("record")
    w.add_argument("source")
    w.add_argument("issue")
    w.add_argument("--write", action="store_true")
    args = parser.parse_args()
    if args.command == "collect":
        result = collect(args.projects)
    else:
        with open(args.source) as f:
            raw = json.load(f)
        rows = [r for x in raw if (r := normalize(x)) is not None]
        if len({r["id"] for r in rows}) != len(rows):
            raise ValueError("duplicate issue")
        result = replay(rows)[0] if args.command == "replay" else record(rows, args.issue, args.write)
    print(json.dumps(result, indent=2, allow_nan=False))


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, StopIteration, subprocess.SubprocessError) as error:
        sys.exit(str(error) or "issue not in source")
