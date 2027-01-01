"""Measure PR review waits and guard the Pilot's promotion of new work.

Use --day YYYY-MM-DD for a 24-hour ICT report or --cap 3 for an intake
check. Exit 0 permits promotion, 3 means hold, and 1 means unverified.
The cap counts green open PRs with a recorded submission for the current
head and no exact-head verdict.
For new implementation work, the Pilot uses the issue's target repository:
  python3 -B scripts/review-queue.py OWNER/REPO --cap 3 --reviewer-login LOGIN --promote ISSUE
Omit --promote to preview the same queue. Review and repair continue through
their normal workflows.

Use --guard-project PROJECT to find recorded submissions waiting for their
first review. Add --apply under a stable, authorized Multica CLI identity to
request review or alert the issue's Pilot. The accompanying timer runs every
five minutes. Set REVIEW_QUEUE_SCRIPT (absolute path), REVIEW_QUEUE_REPO,
REVIEW_QUEUE_PROJECT, REVIEW_QUEUE_LOGIN (trusted GitHub verdict author),
MULTICA_CLI_PATH and MULTICA_GH_PATH in ~/.config/review-submission-guard.env.
Use the same authorized identity on each invocation. The timer's state
directory keeps the first observation so later issue edits do not restart
the wait. A read-only invocation uses the issue's last update as an upper
bound on the submission time and opens no local state.
"""

import argparse
from contextlib import closing
import datetime as dt
import json
import os
from pathlib import Path
import re
import sqlite3
import statistics
import subprocess
import sys
import tempfile
from uuid import UUID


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


def first_verdict(pr, reviewer_logins, exact_head=True):
    head = pr["headRefOid"]
    verdicts = [
        review["submittedAt"]
        for review in pr["reviews"]
        if review["state"] in {"APPROVED", "CHANGES_REQUESTED"}
        and (not exact_head or review_commit(review) == head)
    ]
    for comment in pr["comments"]:
        if github_login(comment["author"]) not in reviewer_logins:
            continue
        for line in comment["body"].splitlines()[:5]:
            match = VERDICT.fullmatch(line.strip(" *"))
            if match and (not exact_head or match[1].lower() == head):
                verdicts.append(comment["createdAt"])
                break
    return min(map(dt.datetime.fromisoformat, verdicts), default=None)


def review_commit(review):
    commit = review["commit"]
    return commit["oid"] if isinstance(commit, dict) else commit


def github_login(author):
    if isinstance(author, str):
        return author.casefold()
    return (author or {}).get("login", "").casefold()


def summarize(prs, workflows, reviewer_logins, day=None, intake_repo=None):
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
        if "hold" in labels or (draft_without_request and not intake_repo):
            continue
        verdict = first_verdict(pr, reviewer_logins)
        if intake_repo and (
            pr["state"] != "OPEN" or verdict is not None or not has_submission(intake_repo, pr)
        ):
            continue
        green = ci_green(pr, workflows, require_evidence=bool(intake_repo))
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


# Include deferred reviews and dispatches waiting on a runtime.
ACTIVE_RUNS = {"queued", "dispatched", "running", "deferred", "waiting_local_directory"}
REVIEW_WAIT = dt.timedelta(minutes=30)
HEAD_SHA = re.compile(r"[a-f0-9]{40}")


def multica(*args):
    return json.loads(subprocess.check_output(
        [os.environ["MULTICA_CLI_PATH"], *args, "--output", "json"], text=True, timeout=30,
    ))


def submitted_issues(project):
    offset = 0
    while True:
        page = multica(
            "issue", "list", "--project", project, "--status", "in_progress,agent_review",
            "--fields", "id,status,updated_at,metadata", "--sort", "created_at",
            "--limit", "100", "--offset", str(offset),
        )
        yield from page["issues"]
        if not page["has_more"]:
            return
        if not page["issues"]:
            raise ValueError("issue page has no rows but reports more results")
        offset += len(page["issues"])


def agent_id(value):
    try:
        return str(UUID(value))
    except (AttributeError, TypeError, ValueError):
        return None


def configured_reviewer(project):
    workflow = multica("project", "workflow", "get", project)["workflow"]
    for step in workflow["steps"]:
        if step["status_key"] == "agent_review":
            handler = step.get("handler") or {}
            if handler.get("type") == "agent":
                return agent_id(handler.get("id"))
    return None


def submission_links(issue_id, repo, submission_id):
    for link in multica("issue", "pull-requests", issue_id)["pull_requests"]:
        if f"{link['repo_owner']}/{link['repo_name']}".casefold() != repo.casefold():
            continue
        if submission_id.startswith("https://github.com/") and submission_id != link["html_url"]:
            continue
        yield link


def has_submission(repo, pr):
    head = pr["headRefOid"]
    offset = 0
    while True:
        page = multica(
            "issue", "list", "--metadata", f"submission_revision={head}",
            "--fields", "id,metadata", "--sort", "created_at",
            "--limit", "100", "--offset", str(offset),
        )
        for issue in page["issues"]:
            meta = issue["metadata"]
            submission_id = meta.get("submission_id")
            if meta.get("submission_revision") != head or not isinstance(submission_id, str) or not submission_id:
                continue
            if any(link["number"] == pr["number"] for link in submission_links(issue["id"], repo, submission_id)):
                return True
        if not page["has_more"]:
            return False
        if not page["issues"]:
            raise ValueError("submission page has no rows but reports more results")
        offset += len(page["issues"])


def current_submission(issue_id, repo, head, submission_id):
    # A submission UUID and a PR URL are both used as submission IDs. In either
    # case require a directly linked open PR at the exact recorded revision.
    matches = []
    for link in submission_links(issue_id, repo, submission_id):
        if link["state"] not in {"open", "draft"}:
            continue
        pr = json.loads(subprocess.check_output([
            os.environ["MULTICA_GH_PATH"], "pr", "view", str(link["number"]), "--repo", repo,
            "--json", "number,headRefOid,state,createdAt,url,reviews,comments",
        ], text=True, timeout=30))
        if pr["state"] == "OPEN" and pr["headRefOid"] == head:
            matches.append(pr)
    if len(matches) > 1:
        raise ValueError("more than one linked pull request has the submitted head")
    return next(iter(matches), None)


def prior_request(issue_id, marker):
    # The comment is the durable receipt after the server's idempotency
    # retention window. Fail closed if we cannot see the full list of roots.
    args = [os.environ["MULTICA_CLI_PATH"], "issue", "comment", "list", issue_id,
            "--roots-only", "--summary", "--compact", "--output", "json"]
    result = subprocess.run(args, text=True, capture_output=True, check=True, timeout=30)
    if "--before-id" in result.stderr or "omitted" in result.stderr:
        raise ValueError("review recovery receipt lookup was truncated")
    return next((c for c in json.loads(result.stdout) if c["content"].startswith(marker)), None)


def request_agent(issue_id, head, kind, content):
    # Retries and simultaneous timer invocations use the same key. The
    # server stores the comment and its delivery obligation together.
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=".", suffix=".md") as body:
        body.write(content + "\n")
        body.flush()
        return multica("issue", "comment", "add", issue_id, "--content-file", body.name,
                       "--idempotency-key", f"review-recovery:{issue_id}:{head}:{kind}")


def observed_submission_time(state, issue_id, head, recorded_by):
    # There is no per-key timestamp for old metadata. Preserve the first
    # upper bound observed for this head so unrelated edits cannot reset it.
    if state is None:
        return recorded_by
    with state:
        saved, = state.execute(
            """INSERT INTO submission_seen (issue_id, head, recorded_by) VALUES (?, ?, ?)
               ON CONFLICT (issue_id, head) DO UPDATE
               SET recorded_by = min(recorded_by, excluded.recorded_by)
               RETURNING recorded_by""",
            (issue_id, head, recorded_by.timestamp()),
        ).fetchone()
    return dt.datetime.fromtimestamp(saved, dt.timezone.utc)


def review_recovery(issue, repo, reviewer, logins, now, state):
    apply = state is not None
    issue_id = issue["id"]
    meta = issue["metadata"] or {}
    submission_id, head = meta.get("submission_id"), meta.get("submission_revision")
    if not isinstance(submission_id, str) or not submission_id or not isinstance(head, str) or not HEAD_SHA.fullmatch(head):
        return None
    pr = current_submission(issue_id, repo, head, submission_id)
    if pr is None:
        return None

    opened = dt.datetime.fromisoformat(pr["createdAt"])
    first = first_verdict(pr, logins, exact_head=False)
    verdict = first_verdict(pr, logins)
    row = {
        "issue": issue_id, "pr": pr["url"], "head": head,
        "opened_at": opened.isoformat(),
        "first_verdict_at": first.isoformat() if first else None,
        "open_to_first_verdict_minutes": round((first - opened).total_seconds() / 60, 2) if first else None,
        "head_verdict_at": verdict.isoformat() if verdict else None,
    }
    # Multica exposes the issue's last metadata write through updated_at.
    # Later edits can move this bound forward, but cannot make it too early.
    recorded_by = dt.datetime.fromisoformat(issue["updated_at"])
    if not verdict:
        recorded_by = observed_submission_time(state, issue_id, head, max(recorded_by, opened))
    if verdict or now - recorded_by < REVIEW_WAIT:
        return dict(row, state="verdict" if verdict else "waiting")

    active = multica("issue", "runs", issue_id, "--active")
    if any(run["agent_id"] == reviewer and run["status"] in ACTIVE_RUNS for run in active):
        return dict(row, state="review_in_flight")
    history = multica("issue", "runs", issue_id)
    if any(run["agent_id"] == reviewer and run["status"] == "deferred" for run in history):
        return dict(row, state="review_in_flight")

    worker, pilot = agent_id(meta.get("worker")), agent_id(meta.get("pilot"))
    if not pilot:
        raise ValueError("recorded submission has no valid Pilot")
    review_marker = f"Review recovery for `{head}`."
    pilot_marker = f"Review recovery needs the Pilot for `{head}`."
    prior = prior_request(issue_id, review_marker)
    if prior and now - dt.datetime.fromisoformat(prior["created_at"]) < REVIEW_WAIT:
        return dict(row, state="review_requested")

    # The runs API cannot distinguish an alternate review from another
    # agent's work on the issue. Let the Pilot resolve that ambiguity.
    other_agent_active = any(run["agent_id"] not in {worker, pilot, reviewer} for run in active)
    if reviewer and worker and reviewer not in {worker, pilot} and not (prior or other_agent_active):
        if not apply:
            return dict(row, state="would_request_review")
        latest = multica("issue", "get", issue_id, "--compact", "--fields", "status,updated_at,metadata")
        if any(latest[key] != issue[key] for key in ("status", "updated_at", "metadata")):
            return dict(row, state="submission_changed")
        posted = request_agent(
            issue_id, head, "review",
            f"{review_marker} [@Reviewer](mention://agent/{reviewer}) "
            f"check reviewer eligibility and review {pr['url']} at this exact head under the existing rules. "
            "Reuse an exact verdict if one already exists. Report the verdict through the normal review path.",
        )
        outcomes = [o for o in posted.get("trigger_outcomes", []) if o["target_id"] == reviewer]
        if not posted.get("no_agent_route") and (
            not outcomes or any(o["status"] in {"queued", "deferred", "coalesced"} for o in outcomes)
        ):
            # A replay has no trigger outcomes. The next pass can verify the
            # saved request and surface one alert if review still did not start.
            return dict(row, state="review_requested", comment_id=posted["id"])

    notice = prior_request(issue_id, pilot_marker)
    if notice:
        delivered = any(
            run["agent_id"] == pilot and (
                run.get("trigger_comment_id") == notice["id"] or
                notice["id"] in (run.get("delivered_comment_ids") or [])
            )
            for run in [*active, *history]
        )
        if not delivered:
            raise ValueError(f"Pilot dispatch unverified; see issue comment {notice['id']}")
        return dict(row, state="pilot_notified", comment_id=notice["id"])
    if not apply:
        return dict(row, state="would_notify_pilot")
    posted = request_agent(
        issue_id, head, "pilot",
        f"{pilot_marker} [@Pilot](mention://agent/{pilot}) "
        f"{pr['url']} still needs a review verdict. Check for review already in flight before arranging an eligible review.",
    )
    pilot_outcomes = posted.get("trigger_outcomes", [])
    if posted.get("no_agent_route") or any(
        o["target_id"] == pilot and o["status"] == "blocked" for o in pilot_outcomes
    ):
        raise ValueError(f"Pilot dispatch blocked; see issue comment {posted['id']}")
    return dict(row, state="pilot_alert_posted", comment_id=posted["id"])


def guard_submissions(project, repo, logins, state):
    reviewer = configured_reviewer(project)
    now = dt.datetime.now(dt.timezone.utc)
    report = {"submissions": [], "errors": []}
    for issue in submitted_issues(project):
        try:
            decision = review_recovery(issue, repo, reviewer, logins, now, state)
            if decision is not None:
                report["submissions"].append(decision)
        except (KeyError, OSError, ValueError, subprocess.SubprocessError) as error:
            report["errors"].append({"issue": issue["id"], "error": str(error)})
    print(json.dumps(report, indent=2))
    return 1 if report["errors"] else 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("repo", help="GitHub owner/repo")
    parser.add_argument("--workflow", action="append", help="required workflow name (default CI)")
    parser.add_argument("--reviewer-login", action="append", default=[],
                        help="trusted GitHub login for exact-head verdict comments (repeatable)")
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--day", type=dt.date.fromisoformat)
    mode.add_argument("--cap", type=int)
    mode.add_argument("--guard-project", help="scan recorded submissions in this project")
    parser.add_argument("--apply", action="store_true", help="send review recovery requests and alerts")
    parser.add_argument("--export", type=Path)
    parser.add_argument("--promote", metavar="ISSUE",
                        help="move an assigned backlog issue to todo if the cap permits")
    args = parser.parse_args()
    if args.cap is not None and args.cap <= 0:
        parser.error("--cap must be positive")
    logins = {login.strip().casefold() for login in args.reviewer_login if login.strip()}
    if args.promote and (args.cap != 3 or not logins):
        parser.error("--promote requires --cap 3 and --reviewer-login")
    if args.promote and args.export:
        parser.error("--promote cannot be combined with --export")
    if args.apply and not args.guard_project:
        parser.error("--apply requires --guard-project")
    if args.guard_project and (not logins or args.export):
        parser.error("--guard-project requires --reviewer-login and writes the report to stdout")
    try:
        if args.guard_project:
            if not args.apply:
                return guard_submissions(args.guard_project, args.repo, logins, None)
            with closing(sqlite3.connect("review-submission-guard.sqlite3")) as state:
                state.execute("""CREATE TABLE IF NOT EXISTS submission_seen (
                    issue_id TEXT, head TEXT, recorded_by REAL NOT NULL, PRIMARY KEY (issue_id, head)
                )""")
                return guard_submissions(args.guard_project, args.repo, logins, state)
        workflows = set(args.workflow or ["CI"])
        if args.cap is not None:
            verify_workflows(args.repo, workflows)
        prs = {}
        if args.day:
            previous_day = args.day - dt.timedelta(days=1)
            prs.update((pr["number"], pr) for pr in read_prs(args.repo, "all", previous_day))
        prs.update((pr["number"], pr) for pr in read_prs(args.repo, "open"))
        report = summarize(
            list(prs.values()), workflows, logins,
            args.day, intake_repo=args.repo if args.cap is not None else None,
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
    except (KeyError, OSError, ValueError, sqlite3.Error, subprocess.SubprocessError) as error:
        print(f"Review queue not verified: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
