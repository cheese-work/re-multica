"""Measure PR review waits and guard the Pilot's promotion of new work.

Use --day YYYY-MM-DD for a 24-hour ICT report or --cap 3 for an intake
check. Exit 0 permits promotion, 3 means hold, and 1 means unverified.
Green drafts count toward the cap even before review is requested.
The check is read-only unless --promote ISSUE is explicitly passed.
Run it for new implementation work, using the issue's target repository.
"""

import argparse
import datetime as dt
import json
import os
from pathlib import Path
import re
import statistics
import subprocess
import sys


FIELDS = "number,author,state,isDraft,headRefOid,closedAt,labels,statusCheckRollup,reviews,comments"
LIMIT = 260
ICT = dt.timezone(dt.timedelta(hours=7))
GREEN = {"SUCCESS", "SKIPPED", "NEUTRAL"}
DEPENDENCY_BOTS = {"app/dependabot", "dependabot[bot]", "app/renovate", "renovate[bot]"}
VERDICT = re.compile(
    r"[^()]+ \([^)]+\) reviewed "
    r"([a-f0-9]{40}): (PASS|CHANGES NEEDED)",
    re.IGNORECASE,
)


def read_prs(repo, state, updated=None):
    command = [
        os.environ["MULTICA_GH_PATH"], "pr", "list", "--repo", repo,
        "--state", state, "--limit", str(LIMIT), "--json", FIELDS,
    ]
    if updated:
        command += ["--search", f"updated:>={updated}"]
    rows = json.loads(subprocess.check_output(command, text=True))
    if len(rows) >= LIMIT:
        raise ValueError(f"{repo}: result reached the {LIMIT}-PR limit")
    return rows


def verify_workflows(repo, workflows):
    command = [
        os.environ["MULTICA_GH_PATH"], "workflow", "list", "--repo", repo,
        "--limit", str(LIMIT), "--json", "name,state",
    ]
    rows = json.loads(subprocess.check_output(command, text=True))
    missing = workflows - {row["name"] for row in rows if row["state"] == "active"}
    if missing:
        raise ValueError(f"{repo}: missing active workflows: {', '.join(sorted(missing))}")


def ci_green(pr, workflows, require_evidence=False):
    latest = {}
    for check in pr["statusCheckRollup"] or []:
        workflow = check.get("workflowName")
        if workflow not in workflows:
            continue
        key = (workflow, check["name"])
        if key not in latest or check["startedAt"] > latest[key]["startedAt"]:
            latest[key] = check
    missing = workflows - {key[0] for key in latest}
    if missing:
        if require_evidence:
            raise ValueError(f"PR #{pr['number']}: missing checks for {', '.join(sorted(missing))}")
        return None
    if any(c.get("conclusion") not in GREEN or not c.get("completedAt") for c in latest.values()):
        return None
    if not any(c["conclusion"] == "SUCCESS" for c in latest.values()):
        return None
    completed = max(dt.datetime.fromisoformat(c["completedAt"]) for c in latest.values())
    if pr["closedAt"] and completed > dt.datetime.fromisoformat(pr["closedAt"]):
        return None
    return completed


def first_verdict(pr, reviewer_logins):
    head = pr["headRefOid"]
    verdicts = [
        review["submittedAt"]
        for review in pr["reviews"]
        if (review["commit"]["oid"] if isinstance(review["commit"], dict) else review["commit"]) == head
        and review["state"] in {"APPROVED", "CHANGES_REQUESTED"}
    ]
    for comment in pr["comments"]:
        if github_login(comment["author"]) not in reviewer_logins:
            continue
        for line in comment["body"].splitlines()[:5]:
            match = VERDICT.fullmatch(line.strip(" *"))
            if match and match[1].lower() == head:
                verdicts.append(comment["createdAt"])
                break
    return min(map(dt.datetime.fromisoformat, verdicts), default=None)


def github_login(author):
    if isinstance(author, str):
        return author.casefold()
    return (author or {}).get("login", "").casefold()


def summarize(prs, workflows, reviewer_logins, day=None, require_evidence=False):
    as_of = dt.datetime.now(dt.timezone.utc)
    start = dt.datetime.combine(day, dt.time(), ICT) if day else None
    candidates = []
    waiting = []
    for pr in prs:
        if github_login(pr["author"]) in DEPENDENCY_BOTS:
            continue
        labels = {label if isinstance(label, str) else label["name"] for label in pr["labels"]}
        labels = {label.casefold() for label in labels}
        draft_without_request = pr["isDraft"] and "codex-review" not in labels
        if "hold" in labels or (draft_without_request and not require_evidence):
            continue
        verdict = first_verdict(pr, reviewer_logins)
        if require_evidence and verdict is not None:
            continue
        green = ci_green(pr, workflows, require_evidence and not draft_without_request)
        if green is None:
            continue
        entry = {"pr": pr["number"], "head": pr["headRefOid"], "green_at": green.isoformat()}
        if pr["state"] == "OPEN" and verdict is None:
            waiting.append({**entry, "minutes_waiting": round((as_of - green).total_seconds() / 60, 2)})
        if start and start <= green < start + dt.timedelta(days=1):
            minutes = None if verdict is None else max(0, (verdict - green).total_seconds() / 60)
            candidates.append({
                **entry,
                "verdict_at": verdict.isoformat() if verdict else None,
                "minutes_to_verdict": round(minutes, 2) if minutes is not None else None,
            })
    waits = [row["minutes_to_verdict"] for row in candidates if row["minutes_to_verdict"] is not None]
    return {
        "checked_prs": len(prs),
        "day_ict": day.isoformat() if day else None,
        "captured_at": as_of.isoformat(),
        "green_in_window": len(candidates),
        "verdicts_found": len(waits),
        "under_two_hours": sum(wait < 120 for wait in waits),
        "median_minutes": round(statistics.median(waits), 2) if waits else None,
        "open_waiting": sorted(waiting, key=lambda row: row["pr"]),
        "cohort": sorted(candidates, key=lambda row: row["pr"]),
    }


def promote_issue(issue):
    cli = os.environ["MULTICA_CLI_PATH"]
    details = json.loads(subprocess.check_output(
        [cli, "issue", "get", "--compact", "--fields", "id,status,assignee_id",
         "--output", "json", "--", issue],
        text=True,
    ))
    if details["status"] != "backlog" or not details.get("assignee_id"):
        raise ValueError(f"{issue}: promotion requires an assigned issue in backlog")
    subprocess.run(
        [cli, "issue", "status", details["id"], "todo", "--output", "table"],
        stdout=sys.stderr, check=True,
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("repo", help="GitHub owner/repo")
    parser.add_argument("--workflow", action="append", help="required workflow name (default CI)")
    parser.add_argument("--reviewer-login", action="append", default=[],
                        help="trusted GitHub login for exact-head verdict comments (repeatable)")
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--day", type=dt.date.fromisoformat)
    mode.add_argument("--cap", type=int)
    parser.add_argument("--export", type=Path)
    parser.add_argument("--promote", metavar="ISSUE",
                        help="move an assigned backlog issue to todo if the cap permits")
    args = parser.parse_args()
    if args.cap is not None and args.cap <= 0:
        parser.error("--cap must be positive")
    if args.promote and args.cap is None:
        parser.error("--promote requires --cap")
    if args.promote and args.export:
        parser.error("--promote cannot be combined with --export")
    try:
        workflows = set(args.workflow or ["CI"])
        if args.cap is not None:
            verify_workflows(args.repo, workflows)
        prs = {}
        if args.day:
            previous_day = args.day - dt.timedelta(days=1)
            prs.update((pr["number"], pr) for pr in read_prs(args.repo, "all", previous_day))
        prs.update((pr["number"], pr) for pr in read_prs(args.repo, "open"))
        report = summarize(
            list(prs.values()), workflows, {login.casefold() for login in args.reviewer_login},
            args.day, require_evidence=args.cap is not None,
        )
        full = args.cap is not None and len(report["open_waiting"]) >= args.cap
        report.update(repo=args.repo, cap=args.cap, stop_new_work=full if args.cap else None)
        if not full and args.promote:
            promote_issue(args.promote)
        output = json.dumps(report, indent=2)
        if args.export:
            args.export.write_text(output + "\n", encoding="utf-8")
        else:
            print(output)
        return 3 if full else 0
    except (KeyError, OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"Review queue not verified: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
