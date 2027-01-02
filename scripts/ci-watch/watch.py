"""Scheduled GitHub runner checks using the existing RC-1247 webhook."""
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone
import fcntl
import hashlib
import json
import os
from itertools import count
from pathlib import Path
import re
import runpy
import subprocess
import sys
from threading import Lock
from uuid import UUID

ORG = "cheese-work"
QUEUE = timedelta(minutes=20)
RECENT = timedelta(hours=1)
RETENTION = timedelta(days=7)
WEBHOOK_LIMIT = 256 * 1024
BATCH_HEADER_ROOM = 1024
BILLING_CAUSE = "refused:billing"
PULL_EVENTS = {"pull_request", "pull_request_target"}
BILLING = "recent account payments have failed or your spending limit needs to be increased"


class Failure(Exception):
    pass


class RunLimit(Failure):
    pass


def when(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


class GitHubCycle:
    def __init__(self):
        self.calls = 0
        self.lock = Lock()

    def __enter__(self):
        cli = os.environ.get("MULTICA_CLI_PATH") or "multica"
        cli_env = os.environ.copy()
        cli_env.pop("GH_TOKEN", None)
        cli_env.pop("MULTICA_TOKEN", None)
        cli_env.pop("MULTICA_SERVER_URL", None)
        try:
            workspace = UUID(os.environ["RC1305_WORKSPACE_ID"])
            result = subprocess.run(
                [cli, "--profile", "rc-sysadmin", "api", "POST",
                 f"/api/daemon/workspaces/{workspace}/github/repo-token",
                 "--field", "purpose=ci-watch", "--yes"],
                env=cli_env, capture_output=True, timeout=35, check=True,
            )
            grant = json.loads(result.stdout)
            token = grant["token"]
            self.repository_selection = grant.get("repository_selection")
            if not isinstance(token, str) or not token:
                raise ValueError("missing token")
        except (KeyError, ValueError, TypeError, OSError, subprocess.SubprocessError):
            raise Failure("CI watcher token mint failed") from None
        self.gh = os.environ.get("MULTICA_GH_PATH") or "gh"
        self.env = {key: value for key, value in os.environ.items()
                    if key in {"PATH", "HOME", "LANG", "LC_ALL", "SSL_CERT_FILE", "SSL_CERT_DIR"}}
        self.env.update(GH_TOKEN=token, GH_PROMPT_DISABLED="1", GH_NO_UPDATE_NOTIFIER="1")
        return self

    def __exit__(self, exc_type, exc, traceback):
        try:
            result = self.request("--method", "DELETE", "installation/token")
            if result.returncode:
                raise Failure("CI watcher token revocation failed")
        except (OSError, subprocess.SubprocessError):
            raise Failure("CI watcher token revocation failed") from None
        finally:
            del self.env["GH_TOKEN"]

    def request(self, *args):
        with self.lock:
            self.calls += 1
        return subprocess.run(
            [self.gh, "api", "--hostname", "github.com", *args],
            env=self.env, capture_output=True, timeout=20,
        )


def api(cycle, route):
    try:
        rows = []
        for page in count(1):
            result = cycle.request(f"{route}&page={page}")
            if result.returncode:
                code = re.search(rb"HTTP [1-5][0-9]{2}", result.stderr)
                raise Failure(code[0].decode() if code else f"gh exit {result.returncode}")
            data = json.loads(result.stdout)
            if isinstance(data, dict) and "workflow_runs" in data and data["total_count"] >= 1000:
                raise RunLimit("GitHub workflow run search limit reached")
            batch = next((data[key] for key in ("workflow_runs", "jobs", "repositories") if key in data), None) if isinstance(data, dict) else data
            rows.extend(batch)
            if len(batch) < 100 or isinstance(data, dict) and len(rows) >= data["total_count"]:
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


def runs_between(gh, route, start, end):
    try:
        window = "..".join(t.isoformat(timespec="seconds").replace("+00:00", "Z") for t in (start, end))
        return gh(f"{route}&created={window}&per_page=100")
    except RunLimit:
        middle = (start + (end - start) / 2).replace(microsecond=0)
        if middle >= end:
            raise
        return runs_between(gh, route, start, middle) + runs_between(gh, route, middle + timedelta(seconds=1), end)


def scan_repo(gh, repo, branch, now, pending, billing_since):
    url = f"repos/{repo}/actions/runs"
    end = now.replace(microsecond=0)
    recent = end - RECENT
    runs = {run["id"]: run for run in runs_between(gh, f"{url}?status=completed", recent, end)}
    # Refusals in long workflows can finish well after the run was created.
    for run in runs_between(gh, f"{url}?status=failure", end - timedelta(days=1), recent - timedelta(seconds=1)):
        if when(run["updated_at"]) >= recent:
            runs[run["id"]] = run
    for status in ("queued", "in_progress"):
        route = f"{url}?status={status}"
        try:
            active = gh(f"{route}&per_page=100")
        except RunLimit:
            active = runs_between(gh, route, datetime(2008, 1, 1, tzinfo=timezone.utc), end)
        for run in active:
            runs[run["id"]] = run

    found, recovered, billing_pickup = {}, {}, None
    oldest = min((when(row["since"]) for row in pending.values()), default=now)
    for run in runs.values():
        if run["event"] not in PULL_EVENTS and run["head_branch"] != branch:
            continue
        if run["conclusion"] in {"cancelled", "skipped"}:
            continue
        updated = when(run["updated_at"])
        open_run = run["status"] in {"queued", "in_progress"}
        should_check = open_run or (run["conclusion"] != "success" and updated >= recent)
        billing_check = billing_since and updated > billing_since and not billing_pickup
        if not (should_check or billing_check or pending and updated > max(oldest, recent)):
            continue
        path = f"{url}/{run['id']}/attempts/{run['run_attempt']}/jobs?per_page=100"
        for job in gh(path):
            labels = sorted(job["labels"])
            key = f"{repo}:{job['id']}"
            if job["runner_id"] or job["runner_name"]:
                started = when(job["started_at"])
                pickup = dict(repo=repo, run_id=run["id"], job_id=job["id"], started_at=job["started_at"])
                if (billing_since and started > billing_since and job["steps"] and
                        job["runner_group_name"] == "GitHub Actions" and "self-hosted" not in labels and
                        (not billing_pickup or started > when(billing_pickup["started_at"]))):
                    billing_pickup = pickup
                for entry, row in pending.items():
                    if (row["workflow"], row["job"], row["labels"]) == (run["path"], job["name"], labels) and started > when(row["since"]):
                        # A different run can show capacity is back, but an original
                        # job that is still queued may still be picked up itself.
                        if not row["cause"].startswith("no-runner:") or key == entry or row["run_id"] not in runs or runs[row["run_id"]]["status"] == "completed":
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
    return found, recovered, billing_pickup


def scan(gh, now, pending):
    found, recovered, errors = {}, {}, {}
    try:
        repos = [repo for repo in gh("installation/repositories?per_page=100")
                 if repo["full_name"].lower().startswith(f"{ORG}/")]
        if not repos:
            raise Failure("no repositories visible")
    except (Failure, KeyError, TypeError, AttributeError) as error:
        return found, recovered, {ORG: str(error) if isinstance(error, Failure) else type(error).__name__}

    expected = set(os.environ.get("RC1305_REQUIRED_REPOS", "").split()) | {row["repo"] for row in pending.values()}
    for name in expected - {repo["full_name"] for repo in repos}:
        errors[name] = "missing from GitHub repository inventory"

    billing_since = max((when(row["since"]) for row in pending.values() if row["cause"] == BILLING_CAUSE), default=None)

    def read(repo):
        name = repo["full_name"]
        try:
            local = {key: row for key, row in pending.items() if row["repo"] == name and row["cause"] != BILLING_CAUSE}
            return name, *scan_repo(gh, name, repo["default_branch"], now, local,
                                    billing_since if repo.get("private") else None), None
        except (Failure, KeyError, TypeError, ValueError) as error:
            return name, {}, {}, None, str(error) if isinstance(error, Failure) else type(error).__name__

    watch = [repo for repo in repos if not repo["archived"] and not repo["disabled"] and
             ((repo["pushed_at"] and now - when(repo["pushed_at"]) <= timedelta(days=30)) or
              any(row["repo"] == repo["full_name"] for row in pending.values()))]
    pickups = []
    with ThreadPoolExecutor(max_workers=6) as workers:
        for name, hits, cleared, pickup, error in workers.map(read, watch):
            found.update(hits)
            recovered.update(cleared)
            if pickup:
                pickups.append(pickup)
            if error:
                errors[name] = error
    latest_refusal = max((when(row["since"]) for row in found.values() if row["cause"] == BILLING_CAUSE),
                         default=billing_since)
    if pickups:
        pickup = max(pickups, key=lambda row: when(row["started_at"]))
        if when(pickup["started_at"]) > latest_refusal:
            recovered.update({key: pickup for key, row in pending.items() if row["cause"] == BILLING_CAUSE})
    return found, recovered, errors


def report_parts(payload):
    """Split the full JSON so one oversized field cannot block delivery."""
    report = json.dumps(payload)
    limit = WEBHOOK_LIMIT - BATCH_HEADER_ROOM
    if len(report) <= limit:
        return [payload]
    # json.dumps uses printable ASCII here. Wrapping a fragment as a JSON
    # string can at most double its size (escaping quotes and backslashes).
    width = limit // 2
    return [dict(action="report", fragment=report[start:start + width])
            for start in range(0, len(report), width)]


def save_state(path, state):
    tmp = path.with_suffix(".new")
    with tmp.open("w") as output:
        json.dump(state, output)
        output.flush()
        os.fsync(output.fileno())
    tmp.replace(path)


def deliver(path, state, post):
    outbox = state["outbox"]
    while outbox["parts"]:
        payload = outbox["parts"][0]
        batch = outbox["batch"]
        key = batch["id"]
        if batch["total"] > 1:
            payload = {**payload, "batch": dict(batch)}
            key += f":{batch['index']}"
        if outbox["retry"]:
            key += f":retry-{outbox['retry']}"
        status, run_id = post(key, payload)
        if status != "accepted" or (batch["total"] > 1 and not run_id):
            if status in {"ignored", "skipped", "duplicate"}:
                outbox["retry"] += 1
                save_state(path, state)
            print("RC-1305: report not accepted", file=sys.stderr)
            return 1
        outbox["parts"].pop(0)
        batch.update(index=batch["index"] + 1, previous_run_id=run_id)
        outbox["retry"] = 0
        if not outbox["parts"]:
            del state["outbox"]
        save_state(path, state)
    return int(bool(state["errors"]))


def publish(path, now, gh, post):
    return publish_scan(path, now, post, lambda pending: scan(gh, now, pending))


def publish_scan(path, now, post, scan_pending):
    state = json.loads(path.read_text()) if path.exists() else {}
    if "outbox" in state:
        return deliver(path, state, post)
    stored = state.get("pending", {})
    expired = {key: row for key, row in stored.items() if now - when(row["since"]) > RETENTION}
    pending = {key: row for key, row in stored.items() if key not in expired}
    # Keep recovered refusal IDs until they age out of discovery.
    resolved = {key: since for key, since in state.get("resolved", {}).items() if now - when(since) <= RECENT}
    found, cleared, errors = scan_pending(pending)
    additions = {key: row for key, row in found.items() if key not in pending and key not in resolved and key not in cleared and now - when(row["since"]) <= RETENTION}
    next_pending = {key: row for key, row in (pending | additions).items() if key not in cleared}
    causes = {row["cause"] for row in additions.values()} | {pending[key]["cause"] for key in cleared}
    causes.update(row["cause"] for row in expired.values())
    incidents = {cause: {
        "new_job_ids": sorted(row["job_id"] for row in additions.values() if row["cause"] == cause),
        "blocked": [row for _, row in sorted(next_pending.items()) if row["cause"] == cause],
        "recovered": [{**pending[key], "pickup": cleared[key]} for key in sorted(cleared) if pending[key]["cause"] == cause],
        "expired": [row for _, row in sorted(expired.items()) if row["cause"] == cause],
        "rerun": [pending[key] for key in sorted(cleared) if pending[key]["job_id"] != cleared[key]["job_id"] and pending[key]["cause"] == cause],
    } for cause in sorted(causes)}
    if not incidents and errors == state.get("errors", {}):
        return int(bool(errors))
    payload = {"action": "report", "incidents": incidents, "errors": errors, "previous_errors": bool(state.get("errors"))}
    digest = hashlib.sha256(json.dumps(payload, sort_keys=True).encode()).hexdigest()[:24]
    sequence = state.get("sequence", 0)
    parts = report_parts(payload)
    batch = dict(id=f"rc1305:{digest}:{sequence}", index=1, total=len(parts), previous_run_id=None)
    resolved.update({key: pending[key]["since"] for key in cleared})
    # Persist both the scan result and its unsent reports before any request.
    state = dict(pending=next_pending, resolved=resolved, errors=errors, sequence=sequence + 1,
                 outbox=dict(parts=parts, batch=batch, retry=0))
    save_state(path, state)
    return deliver(path, state, post)


def preflight():
    required = set(os.environ["RC1305_REQUIRED_REPOS"].split())
    probe = os.environ["RC1305_PREFLIGHT_REPO"]
    run_id = int(os.environ["RC1305_PREFLIGHT_RUN_ID"])
    check_id = int(os.environ["RC1305_PREFLIGHT_CHECK_ID"])
    if probe not in required or min(run_id, check_id) < 1:
        raise Failure("preflight: invalid private repository probe configuration")
    cycle = GitHubCycle()
    try:
        with cycle:
            if cycle.repository_selection != "all":
                raise Failure("preflight: GitHub grant must select all repositories")
            repos = api(cycle, "installation/repositories?per_page=100")
            if not required <= {repo["full_name"] for repo in repos if repo["private"]}:
                raise Failure("preflight: private repository inventory incomplete")
            repo = f"repos/{probe}"
            jobs = api(cycle, f"{repo}/actions/runs/{run_id}/attempts/1/jobs?per_page=100")
            if not jobs:
                raise Failure("preflight: no private jobs")
            if not api(cycle, f"{repo}/check-runs/{check_id}/annotations?per_page=100"):
                raise Failure("preflight: no private annotations")
            api(cycle, f"{repo}/commits/{jobs[0]['head_sha']}/pulls?per_page=100")
    finally:
        print(f"RC-1305: GitHub API calls (preflight, including revoke): {cycle.calls}")
    print("RC-1305: private repository inventory, jobs, annotations and PR lookup passed")


def publish_cycle(path, now, post):
    def scan_pending(pending):
        cycle = GitHubCycle()
        found, cleared, errors = {}, {}, {}
        try:
            with cycle:
                found, cleared, errors = scan(lambda route: api(cycle, route), now, pending)
        except Failure as error:
            source = "github-token" if cycle.calls else ORG
            errors[source] = str(error)
        finally:
            print(f"RC-1305: GitHub API calls (cycle, including revoke): {cycle.calls}")
        return found, cleared, errors

    # publish_scan delivers any outstanding report before calling scan_pending.
    return publish_scan(path, now, post, scan_pending)

def run_live(legacy_path, hook_path, state_path):
    os.umask(0o077)
    legacy = runpy.run_path(legacy_path)
    hook = json.loads(Path(hook_path).read_text())["url"]
    path = Path(state_path)

    def post(key, payload):
        result = legacy["post"](hook, key, {"X-Event-Type": "rc1305.runner-watch"}, payload)
        print("RC-1305:", key, result.get("status"), result.get("run_id", ""))
        if result.get("status") == "accepted" or (result.get("status") == "duplicate" and result.get("run_id")):
            return "accepted", result.get("run_id")
        return result.get("status"), None

    with path.with_suffix(".lock").open("w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        now = datetime.now(timezone.utc)
        if publish_cycle(path, now, post):
            return 1
        heartbeat = legacy["post"](hook, f"rc1305-heartbeat:{now:%Y-%m-%dT%H}", {"X-Event-Type": "rc1305.heartbeat"}, {"ok": True})
        if heartbeat.get("status") == "duplicate" or heartbeat.get("reason") == "event_filtered":
            return 0
        print("RC-1305: heartbeat not recorded", file=sys.stderr)
        return 1


if __name__ == "__main__":
    try:
        if sys.argv[1:] == ["--preflight"]:
            preflight()
        else:
            sys.exit(run_live(*sys.argv[1:]))
    except Failure as error:
        sys.exit(f"RC-1305: {error}")
    except (OSError, ValueError, TypeError, KeyError) as error:
        sys.exit(f"RC-1305: check failed: {type(error).__name__}")
