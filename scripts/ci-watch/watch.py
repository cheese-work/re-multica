"""Runner checks for the RC-1247 systemd service and webhook."""
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys

ORG = "cheese-work"
QUEUE = timedelta(minutes=20)
RECENT = timedelta(hours=1)
PULL_EVENTS = {"pull_request", "pull_request_target"}
BILLING = "recent account payments have failed or your spending limit needs to be increased"


class Failure(Exception):
    pass


def when(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def api(route):
    gh = os.environ.get("MULTICA_GH_PATH") or "gh"
    try:
        result = subprocess.run([gh, "api", "--paginate", "--slurp", route], capture_output=True, timeout=20)
        if result.returncode:
            code = re.search(rb"HTTP [1-5][0-9]{2}", result.stderr)
            raise Failure(code[0].decode() if code else f"gh exit {result.returncode}")
        pages = json.loads(result.stdout)
        key = next((key for key in ("workflow_runs", "jobs") if key in pages[0]), None) if pages else None
        rows = [row for page in pages for row in (page[key] if key else page)]
        if key == "workflow_runs" and len(rows) >= 1000:
            raise Failure("GitHub workflow run search limit reached")
        return rows
    except (subprocess.TimeoutExpired, OSError, ValueError, TypeError, KeyError) as error:
        raise Failure(type(error).__name__) from None


def classify(gh, repo, run, job, now):
    if job["runner_id"] or job["runner_name"] or job["steps"]:
        return None
    if job["status"] == "queued" and now - when(job["created_at"]) >= QUEUE:
        pool = "/".join(filter(None, (job["runner_group_name"], ",".join(sorted(job["labels"])))))
        return "no-runner:" + pool, job["created_at"], None
    if run["conclusion"] in {"cancelled", "skipped"} or job["conclusion"] not in {"failure", "startup_failure"}:
        return None
    if now - when(job["completed_at"]) > RECENT:
        return None
    for annotation in gh(f"repos/{repo}/check-runs/{job['id']}/annotations?per_page=100"):
        message = annotation["message"]
        if (annotation["path"], annotation["annotation_level"]) == (".github", "failure") and message.startswith("The job was not started because "):
            cause = "billing" if BILLING in message else hashlib.sha256(message.encode()).hexdigest()[:16]
            return "refused:" + cause, job["completed_at"], message
    return None


def scan_repo(gh, repo, branch, now, pending):
    url = f"repos/{repo}/actions/runs"
    within = (now - RECENT).date().isoformat()
    runs = {}
    for args in (f"created=%3E%3D{within}", "status=queued", "status=in_progress"):
        for run in gh(f"{url}?{args}&per_page=100"):
            runs[run["id"]] = run

    found, recovered = {}, {}
    oldest = min((when(row["since"]) for row in pending.values()), default=now)
    for run in runs.values():
        if run["event"] not in PULL_EVENTS and run["head_branch"] != branch:
            continue
        if run["conclusion"] in {"cancelled", "skipped"}:
            continue
        updated = when(run["updated_at"])
        open_run = run["status"] in {"queued", "in_progress"}
        should_check = open_run or (run["conclusion"] != "success" and now - updated <= RECENT)
        if not should_check and (not pending or updated <= oldest):
            continue
        path = f"{url}/{run['id']}/attempts/{run['run_attempt']}/jobs?per_page=100"
        for job in gh(path):
            labels = sorted(job["labels"])
            key = f"{repo}:{job['id']}"
            if job["runner_id"] or job["runner_name"]:
                for entry, row in pending.items():
                    if (row["workflow"], row["job"], row["labels"]) == (run["path"], job["name"], labels) and when(job["started_at"]) > when(row["since"]):
                        # A different run can show capacity is back, but an original
                        # job that is still queued may still be picked up itself.
                        if not row["cause"].startswith("no-runner:") or key == entry or row["run_id"] not in runs or runs[row["run_id"]]["status"] == "completed":
                            pickup = dict(run_id=run["id"], job_id=job["id"], started_at=job["started_at"])
                            if entry not in recovered or key == entry:
                                recovered[entry] = pickup
                continue
            signal = classify(gh, repo, run, job, now)
            if signal:
                cause, since, annotation = signal
                pulls = run["pull_requests"]
                if not pulls and run["event"] in PULL_EVENTS:
                    pulls = [pr for pr in gh(f"repos/{repo}/commits/{run['head_sha']}/pulls?per_page=100")
                             if pr["head"]["ref"] == run["head_branch"]]
                found[key] = dict(repo=repo, run_id=run["id"], attempt=run["run_attempt"], job_id=job["id"],
                                  workflow=run["path"], job=job["name"], labels=labels,
                                  cause=cause, since=since, annotation=annotation, pulls=sorted({pr["number"] for pr in pulls}))
    return found, recovered


def scan(gh, now, pending):
    found, recovered, errors = {}, {}, {}
    try:
        repos = gh(f"orgs/{ORG}/repos?type=all&per_page=100")
        if not repos:
            raise Failure("no repositories visible")
    except Failure as error:
        return found, recovered, {ORG: str(error)}

    expected = set(os.environ.get("RC1305_REQUIRED_REPOS", "").split()) | {row["repo"] for row in pending.values()}
    for name in expected - {repo["full_name"] for repo in repos}:
        errors[name] = "missing from GitHub repository inventory"

    def read(repo):
        name = repo["full_name"]
        try:
            return name, *scan_repo(gh, name, repo["default_branch"], now,
                                    {key: row for key, row in pending.items() if row["repo"] == name}), None
        except (Failure, KeyError, TypeError, ValueError) as error:
            return name, {}, {}, str(error) if isinstance(error, Failure) else type(error).__name__

    watch = [repo for repo in repos if not repo["archived"] and not repo["disabled"] and
             ((repo["pushed_at"] and now - when(repo["pushed_at"]) <= timedelta(days=30)) or
              any(row["repo"] == repo["full_name"] for row in pending.values()))]
    with ThreadPoolExecutor(max_workers=6) as workers:
        for name, hits, cleared, error in workers.map(read, watch):
            found.update(hits)
            recovered.update(cleared)
            if error:
                errors[name] = error
    return found, recovered, errors


def publish(path, now, gh, post):
    state = json.loads(path.read_text()) if path.exists() else {}
    pending = state.get("pending", {})
    # Keep recovered refusal IDs until they age out of discovery.
    resolved = {key: since for key, since in state.get("resolved", {}).items() if now - when(since) <= RECENT}
    found, cleared, errors = scan(gh, now, pending)
    additions = {key: row for key, row in found.items() if key not in pending and key not in resolved and key not in cleared}
    next_pending = {key: row for key, row in (pending | additions).items() if key not in cleared}
    causes = {row["cause"] for row in additions.values()} | {pending[key]["cause"] for key in cleared}
    incidents = {cause: {
        "new_job_ids": sorted(row["job_id"] for row in additions.values() if row["cause"] == cause),
        "blocked": [row for _, row in sorted(next_pending.items()) if row["cause"] == cause],
        "recovered": [{**pending[key], "pickup": cleared[key]} for key in sorted(cleared) if pending[key]["cause"] == cause],
        "rerun": [pending[key] for key in sorted(cleared) if pending[key]["job_id"] != cleared[key]["job_id"] and pending[key]["cause"] == cause],
    } for cause in sorted(causes)}
    if not incidents and errors == state.get("errors", {}):
        return int(bool(errors))
    payload = {"action": "report", "incidents": incidents, "errors": errors, "previous_errors": bool(state.get("errors"))}
    digest = hashlib.sha256(json.dumps(payload, sort_keys=True).encode()).hexdigest()[:24]
    key = f"rc1305:{digest}:{state.get('sequence', 0)}"
    status = post(key, payload)
    tmp = path.with_suffix(".new")
    if status != "accepted":
        if status in {"ignored", "skipped", "duplicate"}:
            tmp.write_text(json.dumps({**state, "sequence": state.get("sequence", 0) + 1}))
            tmp.replace(path)
        print("RC-1305: report not accepted", file=sys.stderr)
        return 1
    resolved.update({key: pending[key]["since"] for key in cleared})
    tmp.write_text(json.dumps(dict(pending=next_pending, resolved=resolved, errors=errors, sequence=state.get("sequence", 0) + 1)))
    tmp.replace(path)
    return int(bool(errors))


def run_live(legacy_path, hook_path, state_path):
    os.umask(0o077)
    legacy = runpy.run_path(legacy_path)
    hook = json.loads(Path(hook_path).read_text())["url"]
    path = Path(state_path)

    def post(key, payload):
        result = legacy["post"](hook, key, {"X-Event-Type": "rc1305.runner-watch"}, payload)
        print("RC-1305:", key, result.get("status"), result.get("run_id", ""))
        if result.get("status") == "accepted" or (result.get("status") == "duplicate" and result.get("run_id")):
            return "accepted"
        return result.get("status")

    with path.with_suffix(".lock").open("w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        now = datetime.now(timezone.utc)
        if publish(path, now, api, post):
            return 1
        heartbeat = legacy["post"](hook, f"rc1305-heartbeat:{now:%Y-%m-%dT%H}", {"X-Event-Type": "rc1305.heartbeat"}, {"ok": True})
        if heartbeat.get("status") == "duplicate" or heartbeat.get("reason") == "event_filtered":
            return 0
        print("RC-1305: heartbeat not recorded", file=sys.stderr)
        return 1


if __name__ == "__main__":
    try:
        sys.exit(run_live(*sys.argv[1:]))
    except (OSError, ValueError, TypeError, KeyError) as error:
        sys.exit(f"RC-1305: check failed: {type(error).__name__}")
