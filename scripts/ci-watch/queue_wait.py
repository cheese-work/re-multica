"""Queue wait of self-hosted CI jobs, so that before and after use one method (RC-1353).

A wait is job.started_at - job.created_at for every job that got a runner and was
created inside the window. Percentiles are nearest-rank. Queued jobs and terminal
jobs without a runner are reported separately, overall and by label set. Runnerless
cancellations include manual cancellations and queue timeouts. Jobs are read only
for runs that changed since the window started.

By default only private repositories are read: public ones stay on GitHub-hosted
runners, and reading their runs would spend most of the API budget. Name in
RC1305_REQUIRED_REPOS the repositories that default discovery must scan.

  python3 -I scripts/ci-watch/queue_wait.py --hours 24 [--end 2026-12-30T09:00:00Z]
"""
import argparse
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone
import json
import math
import os
from pathlib import Path
import runpy
import sys

WATCH = runpy.run_path(str(Path(__file__).with_name("watch.py")))
api, runs_between, when, Failure, ORG = (WATCH[name] for name in ("api", "runs_between", "when", "Failure", "ORG"))
SLOW = 60
# A rerun can start up to 30 days after creation and a workflow can run for 35 days.
LOOKBACK = timedelta(days=30 + 35)


def repo_jobs(gh, repo, label, start, end):
    url = f"repos/{repo}/actions/runs"
    runs = runs_between(gh, f"{url}?exclude_pull_requests=true", start - LOOKBACK, end)
    rows = []
    for run in runs:
        # A skipped run never asks for a runner. A run that finished before the
        # window cannot hold a job created inside it.
        if run["conclusion"] == "skipped" or run["status"] == "completed" and when(run["updated_at"]) < start:
            continue
        for job in gh(f"{url}/{run['id']}/jobs?filter=all&per_page=100"):
            if label not in job["labels"] or not start <= when(job["created_at"]) <= end:
                continue
            assigned = bool(job["runner_id"] or job["runner_name"])
            status, conclusion = job["status"], job["conclusion"]
            if not assigned and not (status == "queued" or status == "completed" and conclusion != "skipped"):
                continue
            # A partial rerun lists the jobs it did not repeat again, with a new
            # creation time and the old execution. They never waited a second time.
            if assigned and job["completed_at"] and when(job["completed_at"]) < when(job["created_at"]):
                continue
            if assigned and not job["started_at"]:
                raise ValueError("assigned job is missing started_at")
            until = when(job["started_at"]) if assigned else end if status == "queued" else None
            wait = max(0, (until - when(job["created_at"])).total_seconds()) if until else None
            rows.append(dict(repo=repo, job=job["name"], labels=",".join(sorted(job["labels"])), assigned=assigned,
                             runner=job["runner_name"], status=status, conclusion=conclusion, created_at=job["created_at"],
                             started_at=job["started_at"], completed_at=job["completed_at"], wait=wait))
    return rows


def stats(waits):
    waits = sorted(waits)
    rank = lambda share: waits[math.ceil(share * len(waits)) - 1] if waits else None
    return dict(jobs=len(waits), over_60s=sum(wait > SLOW for wait in waits), p50=rank(0.5), p90=rank(0.9),
                max=waits[-1] if waits else None)


def summarize(rows):
    summary = stats([row["wait"] for row in rows if row["assigned"]])
    summary["still_queued_over_60s"] = sum(
        not row["assigned"] and row["status"] == "queued" and row["wait"] > SLOW for row in rows)
    summary["runnerless_terminal"] = dict(Counter(
        row["conclusion"] or "unknown" for row in rows if not row["assigned"] and row["status"] == "completed"))
    return summary


def measure(gh, repos, label, start, end):
    """Return (summary, rows). A repository that cannot be read is named in summary["errors"]."""
    if start.utcoffset() is None or end.utcoffset() is None:
        raise ValueError("measurement bounds must include a UTC offset")
    start, end = start.astimezone(timezone.utc), end.astimezone(timezone.utc)
    def read(repo):
        try:
            return repo, repo_jobs(gh, repo, label, start, end), None
        except (Failure, KeyError, TypeError, ValueError) as error:
            return repo, [], f"{type(error).__name__}: {error}"

    rows, errors = [], {}
    with ThreadPoolExecutor(max_workers=4) as pool:
        for repo, found, error in pool.map(read, repos):
            rows += found
            if error:
                errors[repo] = error
    summary = dict(start=start.isoformat(), end=end.isoformat(), label=label, **summarize(rows))
    summary["by_labels"] = {labels: summarize([row for row in rows if row["labels"] == labels])
                            for labels in sorted({row["labels"] for row in rows})}
    summary["errors"] = errors
    return summary, rows


def discover(gh):
    """Return (private repositories to read, what makes the inventory incomplete)."""
    listed = gh(f"orgs/{ORG}/repos?type=all&per_page=100")
    visible = {repo["full_name"] for repo in listed}
    required = set(os.environ.get("RC1305_REQUIRED_REPOS", "").split())
    repos = [repo["full_name"] for repo in listed
             if repo["private"] and not repo["archived"] and not repo["disabled"]]
    errors = {name: "excluded from the scan (public, archived, or disabled)" if name in visible
              else "missing from GitHub repository inventory" for name in sorted(required.difference(repos))}
    if not repos:
        errors[ORG] = "no repositories visible"
    return repos, errors


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--hours", type=float, default=24)
    parser.add_argument("--end", type=when, help="end of the window, ISO 8601 (default: now)")
    parser.add_argument("--label", default="cheese-x99")
    parser.add_argument("--repo", action="append", help=f"owner/name, repeatable (default: private repos of {ORG})")
    parser.add_argument("--dump", type=Path, help="also write one JSON line per job to this file")
    args = parser.parse_args(argv)
    if not (math.isfinite(args.hours) and args.hours > 0):
        parser.error("--hours must be a positive number")
    end = args.end or datetime.now(timezone.utc).replace(microsecond=0)
    if end.utcoffset() is None:
        parser.error("--end must include a UTC offset")
    end = end.astimezone(timezone.utc)
    try:
        repos, missing = (args.repo, {}) if args.repo else discover(api)
    except Failure as error:
        print(f"cannot list repositories: {error}", file=sys.stderr)
        return 2
    summary, rows = measure(api, repos, args.label, end - timedelta(hours=args.hours), end)
    summary["errors"].update(missing)
    summary["repos"] = len(repos)
    if args.dump:
        args.dump.write_text("".join(json.dumps(row) + "\n" for row in rows))
    print(json.dumps(summary, indent=2))
    # A partial number must not pass as a measurement.
    return 2 if summary["errors"] else 0


if __name__ == "__main__":
    sys.exit(main())
