"""Enumerate and route main CI failures from the RC-1247 autopilot."""
import argparse
import hashlib
import json
import os
import re
import subprocess
import tempfile
from pathlib import Path
from urllib.parse import urlencode

REPO = "cheese-work/re-multica"
API = f"repos/{REPO}/actions"
WEB = f"https://github.com/{REPO}/actions/runs"
PROJECT = "079d24d1-f35b-4d06-a32f-8a6f3bd94dbf"
DEVPOOL = "4fafa1d9-9de6-4f3f-91c5-ca09be6f7605"
FAILED = {"failure", "timed_out", "startup_failure"}
EVENTS = {"push", "schedule", "workflow_dispatch"}


def command(*args):
    result = subprocess.run(args, check=True, stdout=subprocess.PIPE, text=True, timeout=60)
    return json.loads(result.stdout)


def collect(gh, run, attempt, head):
    path = f"{API}/runs/{run}/attempts/{attempt}"
    verified = gh(path)
    expected = {
        "id": run, "run_attempt": attempt, "head_sha": head,
        "head_branch": "main", "status": "completed", "path": ".github/workflows/ci.yml",
    }
    if any(verified.get(key) != value for key, value in expected.items()) or (
        verified.get("event") not in EVENTS or verified.get("conclusion") not in FAILED
    ):
        raise ValueError("GitHub attempt does not match the verified main CI failure")

    jobs = {}
    page = 1
    while True:
        batch = gh(f"{path}/jobs?per_page=100&page={page}")
        for job in batch["jobs"]:
            if job["id"] in jobs or job["run_id"] != run or job.get("run_attempt") != attempt:
                raise ValueError("Duplicate job or job from a different attempt")
            jobs[job["id"]] = job
        if len(jobs) == batch["total_count"]:
            break
        if not batch["jobs"] or len(jobs) > batch["total_count"]:
            raise ValueError("Incomplete attempt jobs")
        page += 1

    newer = gh(f"{API}/workflows/ci.yml/runs?" + urlencode({
        "branch": "main", "status": "completed", "per_page": 1,
    }))["workflow_runs"]
    state = "no newer green completed run observed"
    if newer and newer[0]["id"] > run and newer[0]["conclusion"] == "success":
        state = f"newer completed run is green ({WEB}/{newer[0]['id']})"
    report = {
        "run": run, "attempt": attempt, "head": head, "url": f"{WEB}/{run}/attempts/{attempt}",
        "completed": verified["updated_at"], "state": state, "jobs": [],
    }
    for job in jobs.values():
        if job["conclusion"] not in FAILED:
            continue
        steps = job["steps"]
        report["jobs"].append({
            "id": job["id"], "name": job["name"], "url": job["html_url"],
            "conclusion": job["conclusion"],
            "runner": job.get("runner_name"),
            "step_count": len(steps),
            "steps": [
                {"number": step["number"], "name": step["name"], "conclusion": step["conclusion"]}
                for step in steps if step["conclusion"] in FAILED
            ],
        })
    return report


def incident_plan(report, triage):
    jobs = {job["id"]: job for job in report["jobs"]}
    decisions = {item["job"]: item for item in triage}
    if len(decisions) != len(triage) or jobs.keys() != decisions.keys():
        raise ValueError("Provide exactly one triage decision for each failed job")
    incidents = {}
    unresolved = [] if jobs else ["attempt has no failed job records"]
    aggregate_only = bool(jobs) and all(item["kind"] == "aggregate" for item in triage)
    for job_id, job in jobs.items():
        decision = decisions[job_id]
        kind = decision["kind"]
        causes = decision.get("causes", [])
        if kind not in {"product", "aggregate", "infrastructure", "unresolved"}:
            raise ValueError(f"Unknown triage decision for job {job_id}")
        if bool(causes) != (kind == "product"):
            raise ValueError(f"Only product failures have actionable causes ({job_id})")
        if kind == "unresolved" or aggregate_only:
            unresolved.append(job_id)
        for cause in causes:
            # Cause comes from verified logs. It excludes attempt, line numbers and log timestamps.
            fingerprint = cause["fingerprint"]
            if (
                not isinstance(fingerprint, str) or not 1 <= len(fingerprint) <= 240
                or fingerprint.strip() != fingerprint or not fingerprint.isprintable()
            ):
                unresolved.append(f"job {job_id}: expected a single-line cause of 1–240 characters")
                continue
            if not cause["evidence"].strip():
                unresolved.append(f"job {job_id}: verified cause evidence is required")
                continue
            digest = hashlib.sha256(fingerprint.encode()).hexdigest()[:24]
            issue = cause.get("issue")
            if issue and not re.fullmatch(r"RC-[1-9][0-9]*", issue):
                unresolved.append(f"job {job_id}: expected an existing RC issue key")
                continue
            item = incidents.setdefault(digest, {"fingerprint": fingerprint, "issue": issue, "evidence": []})
            if item["issue"] != issue:
                raise ValueError(f"Conflicting owners for {fingerprint}")
            item["evidence"].append(f"- {job['name']} ({job['url']}) — {cause['evidence']}")
    return incidents, unresolved


def apply(report, triage, multica):
    incidents, unresolved = incident_plan(report, triage)
    outcomes = []
    for digest, item in incidents.items():
        marker = f"main-ci-{digest}"
        try:
            outcome = deliver(report, item, marker, multica)
            outcomes.append({"cause": item["fingerprint"], "result": outcome})
        except (ValueError, OSError, KeyError, subprocess.SubprocessError) as exc:
            outcomes.append({"cause": item["fingerprint"], "error": str(exc)})
    return {"incidents": outcomes, "unresolved_jobs": unresolved}


def find_incident(title, marker, multica):
    digest = marker.removeprefix("main-ci-")
    found = multica("issue", "search", digest, "--project", PROJECT, "--limit", "50", "--output", "json")
    if len(found["issues"]) >= 50:
        raise ValueError(f"Search results truncated for {marker}")
    matches = [
        issue for issue in found["issues"]
        if issue["title"] == title and issue.get("status_category") not in {"done", "closed"}
    ]
    if len(matches) > 1:
        raise ValueError(f"Multiple open incidents for {marker}")
    return matches[0]["identifier"] if matches else None


def deliver(report, item, marker, multica):
    title = f"Main CI failure [{marker}] {item['fingerprint']}"
    found = find_incident(title, marker, multica)
    target = item["issue"] or found
    if target and found and target != found:
        raise ValueError(f"Conflicting open incidents for {marker}")
    body = "\n".join([
        f"Main CI failed on [run {report['run']}, attempt {report['attempt']}]({report['url']}).",
        f"Head `{report['head']}` · {report['completed']} · {report['state']}.",
        "", f"Cause: `{item['fingerprint']}`", *item["evidence"], "",
    ])
    with tempfile.TemporaryDirectory(dir=".") as directory:
        path = Path(directory, "incident.md")
        if not target:
            path.write_text(body + "\nFix the cause or stabilize the test and verify green main CI.\n", encoding="utf-8")
            try:
                issue = multica(
                    "issue", "create", "--title", title, "--description-file", str(path),
                    "--project", PROJECT, "--status", "todo", "--assignee-id", DEVPOOL,
                    "--property", "Type=Incident", "--output", "json",
                )
            except (subprocess.CalledProcessError, subprocess.TimeoutExpired, ValueError):
                # Another delivery may have won the server's duplicate-title lock,
                # or this create may have committed before its response was lost.
                target = find_incident(title, marker, multica)
                if not target:
                    raise
            else:
                return {"issue": issue["identifier"], "owner": DEVPOOL, "action": "created"}

        issue = multica("issue", "get", target, "--compact", "--output", "json")
        if issue["status_category"] in {"done", "closed"} or not issue.get("assignee_id"):
            raise ValueError(f"{target} must be open with an assigned owner")
        if report["url"] in issue.get("description", "") and issue["title"] == title:
            return {"issue": target, "owner": issue["assignee_id"], "action": "already recorded"}
        path.write_text(body + f"\n{marker}\n", encoding="utf-8")
        multica(
            "issue", "comment", "add", target, "--content-file", str(path),
            "--idempotency-key", f"{marker}-{report['run']}-{report['attempt']}", "--output", "json",
        )
        return {"issue": target, "owner": issue["assignee_id"], "action": "updated"}


def github(path):
    gh = os.environ.get("MULTICA_GH_PATH")
    if gh:
        return command(gh, "api", path)
    return command(os.environ["MULTICA_CLI_PATH"], "gh", "api", path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest="action", required=True)
    read = actions.add_parser("collect")
    read.add_argument("run", type=int)
    read.add_argument("attempt", type=int)
    read.add_argument("head")
    for action in ("plan", "apply"):
        handle = actions.add_parser(action)
        handle.add_argument("report", type=Path)
        handle.add_argument("triage", type=Path)
    args = parser.parse_args()
    if args.action == "collect":
        if args.run < 1 or args.attempt < 1 or not re.fullmatch(r"[0-9a-f]{40}", args.head):
            parser.error("expected positive run and attempt and full head SHA")
        result = collect(github, args.run, args.attempt, args.head)
    else:
        report = json.loads(args.report.read_text(encoding="utf-8"))
        triage = json.loads(args.triage.read_text(encoding="utf-8"))
        if args.action == "plan":
            incidents, unresolved = incident_plan(report, triage)
            result = {"report": report, "incidents": incidents, "unresolved_jobs": unresolved}
        else:
            verified = collect(github, report["run"], report["attempt"], report["head"])
            if verified["jobs"] != report["jobs"]:
                raise ValueError("Attempt jobs changed since triage")
            result = apply(verified, triage, lambda *argv: command(os.environ["MULTICA_CLI_PATH"], *argv))
    print(json.dumps(result, indent=2, ensure_ascii=False))
    return int(bool(result.get("unresolved_jobs")) or any(
        "error" in item for item in result.get("incidents", []) if isinstance(item, dict)
    ))


if __name__ == "__main__":
    raise SystemExit(main())
