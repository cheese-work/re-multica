"""Exercise the scanner and policy with deterministic inputs."""
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import tempfile
import sys

from watch import Failure, scan, publish
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / ".github/actions/hosted-runner-policy"))
from hosted_policy import hosted, violations

NOW = datetime(2026, 12, 29, 10, tzinfo=timezone.utc)
ORG = "cheese-work/"
BILLING = "The job was not started because recent account payments have failed or your spending limit needs to be increased."


def gh_fixture(route):
    path = route.split("?")[0]
    if path == "installation/repositories":
        return [
            dict(full_name=ORG + repo, default_branch="main", pushed_at=NOW.isoformat(),
                 archived=False, disabled=False)
            for repo in ("one", "two", "three")
        ]
    repo = path.split("/")[2]
    if path.endswith("/actions/runs"):
        return [dict(id=1, run_attempt=1, status="completed", conclusion="failure", path=".github/workflows/ci.yml",
                     event="push" if repo == "one" else "pull_request", head_branch="main", head_sha="abc",
                     pull_requests=[dict(number=13)], updated_at=NOW.isoformat())]
    if path.endswith("/jobs"):
        base = dict(name="CI", runner_id=0, runner_name="", steps=[], status="completed", conclusion="failure",
                    labels=["ubuntu-24.04"], runner_group_name="", created_at=(NOW - timedelta(minutes=21)).isoformat(),
                    started_at=NOW.isoformat(), completed_at=NOW.isoformat())
        jobs = [dict(base, id=3), dict(base, id=4, runner_id=7, steps=[{}]), dict(base, id=5, conclusion="cancelled")]
        if repo == "three":
            jobs.append(dict(base, id=6, status="queued", conclusion=None, completed_at=None,
                             labels=["linux", "self-hosted"]))
        return jobs
    if path.endswith("/check-runs/3/annotations"):
        return [dict(path=".github", annotation_level="failure", message=BILLING)]
    raise AssertionError(path)


found, recovered, errors = scan(gh_fixture, NOW, {})
assert not errors and not recovered
assert {row["repo"] for row in found.values() if row["cause"] == "refused:billing"} == {ORG + r for r in ("one", "two", "three")}
assert [row["cause"] for row in found.values()].count("no-runner:linux,self-hosted") == 1
assert len(found) == 4

def broken(route):
    if route.startswith("repos/cheese-work/two/"):
        raise Failure("gh API failed")
    return gh_fixture(route)


found_partial, _, errors = scan(broken, NOW, {})
assert len(found_partial) == 3 and list(errors) == ["cheese-work/two"]

def healthy(route):
    data = gh_fixture(route)
    if route.endswith("/jobs?per_page=100") and "/three/" in route:
        for job in data:
            if job["id"] == 6:
                job.update(runner_id=50, runner_name="runner", status="in_progress",
                           started_at=(NOW + timedelta(minutes=1)).isoformat())
    return data


_, recovered, _ = scan(healthy, NOW + timedelta(minutes=2), found)
assert recovered["cheese-work/three:6"]["job_id"] == 6
assert not hosted(["self-hosted", "linux"])
assert hosted("ubuntu-24.04") and hosted("${{ matrix.runner }}") and hosted({"group": "large"})

with tempfile.TemporaryDirectory() as directory:
    root = Path(directory)
    workflows = root / ".github/workflows"
    workflows.mkdir(parents=True)
    workflow = workflows / "ci.yml"
    workflow.write_text("jobs:\n  current:\n    runs-on: ubuntu-24.04\n")
    allowed = {"ci.yml:current": {"runs-on": "ubuntu-24.04", "reason": "Existing job"}}
    assert not violations(root, allowed)
    workflow.write_text(workflow.read_text() + "  planted:\n    runs-on: [windows-latest]\n")
    assert violations(root, allowed) == ["ci.yml:planted"]

with tempfile.TemporaryDirectory() as directory:
    state = Path(directory) / "state.json"
    deliveries = []

    def post(key, payload):
        deliveries.append((key, payload))
        return "accepted", None

    assert publish(state, NOW, gh_fixture, post) == 0
    assert len(deliveries) == 1 and len(deliveries[0][1]["incidents"]["refused:billing"]["blocked"]) == 3
    assert publish(state, NOW, gh_fixture, post) == 0 and len(deliveries) == 1
    assert publish(state, NOW, broken, post) == 1 and "cheese-work/two" in deliveries[-1][1]["errors"]
    assert publish(state, NOW + timedelta(minutes=2), healthy, post) == 0
    recovery = deliveries[-1][1]["incidents"]["no-runner:linux,self-hosted"]
    assert not recovery["blocked"] and not recovery["rerun"] and recovery["recovered"][0]["job_id"] == 6
    assert "cheese-work/three:6" not in json.loads(state.read_text())["pending"]


def test_busy_repo():
    from subprocess import CompletedProcess, TimeoutExpired
    from unittest.mock import patch
    from urllib.parse import parse_qs, urlsplit

    from watch import api, when

    queued_run = dict(gh_fixture("repos/cheese-work/three/actions/runs")[0],
                      id=2, status="in_progress", conclusion=None)
    busy = [
        dict(gh_fixture("repos/cheese-work/one/actions/runs")[0], id=i,
             created_at=(NOW - timedelta(minutes=offset)).isoformat(),
             conclusion="success" if i != 1200 else "failure")
        for i, offset in enumerate([55] * 600 + [5] * 600, start=1)
    ]
    pages_read = []

    def github(command, **kwargs):
        route = urlsplit(command[-1])
        if "--paginate" in command and route.path.endswith("/actions/runs"):
            raise TimeoutExpired(command, kwargs["timeout"])
        query = parse_qs(route.query)
        if route.path == "installation/repositories":
            data = gh_fixture(route.path)[-1:]
        elif route.path.endswith("/actions/runs"):
            status = query.get("status", ["completed"])[0]
            rows = [queued_run] if status == "in_progress" else []
            if status in {"completed", "failure"}:
                start, end = map(when, query["created"][0].split(".."))
                rows = [row for row in busy if start <= when(row["created_at"]) <= end and
                        (status == "completed" or row["conclusion"] == status)]
            page = int(query.get("page", ["1"])[0])
            pages_read.append((status, page))
            data = dict(total_count=len(rows), workflow_runs=rows[(page - 1) * 100:min(page * 100, 1000)])
        elif "1200/" in route.path:
            data = dict(jobs=gh_fixture(route.path)[:1])
        elif route.path.endswith("/jobs"):
            data = dict(jobs=gh_fixture(route.path)[-1:])
        else:
            data = gh_fixture(route.path)
        response = [data] if "--slurp" in command else data
        return CompletedProcess(command, 0, stdout=json.dumps(response).encode(), stderr=b"")

    from watch import GitHubCycle
    cycle = GitHubCycle()
    cycle.gh, cycle.env = "gh-test", {}
    with patch("subprocess.run", side_effect=github):
        hits, _, errors = scan(lambda route: api(cycle, route), NOW, {})
    assert not errors, errors
    assert {row["run_id"] for row in hits.values()} == {2, 1200}, hits
    assert max(page for _, page in pages_read) > 1


def test_idle_billing_prs():
    restored = NOW + timedelta(days=3)

    def pickup(route):
        path = route.split("?")[0]
        if path.startswith("installation/"):
            return [dict(row, private=True) for row in gh_fixture(route)]
        repo = path.split("/")[2]
        if path.endswith("/actions/runs"):
            if repo != "one" or "status=queued" in route or "status=in_progress" in route:
                return []
            return [dict(gh_fixture(route)[0], id=2, conclusion="success", updated_at=restored.isoformat(),
                         path=".github/workflows/other.yml")]
        if path.endswith("/jobs"):
            return [dict(gh_fixture(route)[0], id=9, runner_id=42, runner_name="GitHub Actions 1",
                         labels=["ubuntu-24.04"], runner_group_name="GitHub Actions", steps=[{}],
                         started_at=restored.isoformat(), conclusion="success")]
        raise AssertionError(route)

    with tempfile.TemporaryDirectory() as directory:
        state = Path(directory) / "state.json"
        deliveries = []

        def post(key, payload):
            deliveries.append(payload)
            return "accepted", None

        assert publish(state, NOW, gh_fixture, post) == 0

        def public(route):
            data = pickup(route)
            if route.startswith("installation/"):
                return [dict(row, private=False) for row in data]
            return data

        assert publish(state, restored, public, post) == 0
        assert len(deliveries) == 1, "a public pickup must leave the billing gate open"

        def self_hosted(route):
            data = pickup(route)
            if "/jobs?" in route:
                return [dict(job, runner_group_name="Default", labels=["self-hosted"]) for job in data]
            return data

        assert publish(state, restored, self_hosted, post) == 0
        assert len(deliveries) == 1, "a private self-hosted pickup must leave the billing gate open"
        assert publish(state, restored, pickup, post) == 0
        assert len(deliveries) == 2, "private hosted pickup must emit a recovery snapshot"
        billing = deliveries[-1]["incidents"]["refused:billing"]
        assert not billing["blocked"]
        assert {row["repo"] for row in billing["rerun"]} == {ORG + r for r in ("one", "two", "three")}
        assert all(row["pickup"]["repo"] == ORG + "one" for row in billing["recovered"])
        assert [row["cause"] for row in json.loads(state.read_text())["pending"].values()] == [
            "no-runner:linux,self-hosted"
        ]


def test_expire_pending():
    with tempfile.TemporaryDirectory() as directory:
        state = Path(directory) / "state.json"
        assert publish(state, NOW, gh_fixture, lambda *_: ("accepted", None)) == 0
        deliveries = []

        def post(key, payload):
            deliveries.append(payload)
            return "accepted", None

        assert publish(state, NOW + timedelta(days=8), gh_fixture, post) == 0
        assert not json.loads(state.read_text())["pending"]
        incidents = deliveries[0]["incidents"]
        assert len(incidents["refused:billing"]["expired"]) == 3
        assert not incidents["refused:billing"]["rerun"]
        assert len(incidents["no-runner:linux,self-hosted"]["expired"]) == 1


def test_large_report():
    restored = NOW + timedelta(days=2)
    repo, cause = ORG + "one", "refused:billing"
    ids = set(range(1000, 2000))
    deliveries, attempts = [], []
    fail_after = None

    def fixture(route, healthy=False):
        path = route.split("?")[0]
        if path.startswith("installation/"):
            return [dict(gh_fixture(route)[0], private=True)]
        if path.endswith("/actions/runs"):
            template = gh_fixture(route)[0]
            if healthy:
                return [dict(template, id=9, conclusion="success", updated_at=restored.isoformat())]
            return [dict(template, id=i, pull_requests=[{"number": i}]) for i in range(1, 5)]
        if path.endswith("/jobs"):
            template = gh_fixture(route)[0]
            if healthy:
                return [dict(template, id=99, runner_id=42, runner_group_name="GitHub Actions",
                             steps=[{}], started_at=restored.isoformat(), conclusion="success")]
            start = 1000 + (int(path.split("/")[-4]) - 1) * 250
            return [dict(template, id=i) for i in range(start, start + 250)]
        return [dict(path=".github", annotation_level="failure", message=BILLING + " 🧪" * 30)]

    def post(key, payload):
        assert len(json.dumps(payload).encode()) <= 256 * 1024, "webhook would return HTTP 413"
        attempts.append(key)
        if len(deliveries) == fail_after:
            return "error 503", None
        run_id = f"run-{len(deliveries)}"
        deliveries.append((run_id, payload))
        return "accepted", run_id

    def check_parts(field, parts):
        assert len(parts) > 1
        for index, (_, body) in enumerate(parts):
            batch = body["batch"]
            assert batch["id"] == parts[0][1]["batch"]["id"]
            assert (batch["index"], batch["total"]) == (index + 1, len(parts))
            assert batch["previous_run_id"] == (parts[index - 1][0] if index else None)
        report = json.loads("".join(body["fragment"] for _, body in parts))
        rows = report["incidents"][cause][field]
        assert {row["job_id"] for row in rows} == ids and len(rows) == len(ids)
        return report["incidents"][cause]

    with tempfile.TemporaryDirectory() as directory:
        state = Path(directory) / "state.json"
        assert publish(state, NOW, fixture, post) == 0
        assert set(check_parts("blocked", deliveries)["new_job_ids"]) == ids
        expiry = Path(directory) / "expiry.json"
        expiry.write_bytes(state.read_bytes())

        offset = len(deliveries)
        fail_after = offset + 1
        assert publish(state, restored, lambda route: fixture(route, healthy=True), post) == 1
        assert len(deliveries) == fail_after
        failed_key = attempts[-1]
        fail_after = None

        def must_not_scan(_):
            raise AssertionError("resume the durable report before scanning GitHub")

        assert publish(state, NOW + timedelta(days=8), must_not_scan, post) == 0
        assert attempts[offset + 2] == failed_key
        recovered = check_parts("rerun", deliveries[offset:])["recovered"]
        assert {row["job_id"] for row in recovered} == ids
        assert not json.loads(state.read_text())["pending"]

        offset = len(deliveries)
        assert publish(expiry, NOW + timedelta(days=8), lambda route: fixture(route, healthy=True), post) == 0
        check_parts("expired", deliveries[offset:])
        assert not json.loads(expiry.read_text())["pending"]


def test_credential_cycle():
    from os import environ
    from subprocess import CompletedProcess
    from unittest.mock import patch
    from watch import preflight, publish_cycle

    calls = []
    reports = []
    token = "synthetic-installation-token"
    revoke_status = 0

    def post(key, payload):
        reports.append(payload)
        return "accepted", "run-1"

    def fake_run(args, **options):
        calls.append(args)
        if args[0] == "multica-test":
            assert args[1:4] == ["--profile", "rc-sysadmin", "api"]
            assert args[-3:] == ["--field", "purpose=ci-watch", "--yes"]
            assert "GH_TOKEN" not in options["env"]
            assert "MULTICA_TOKEN" not in options["env"]
            return CompletedProcess(args, 0, json.dumps({"token": token, "repository_selection": "selected"}).encode(), b"")
        assert args[:4] == ["gh-test", "api", "--hostname", "github.com"]
        assert options["env"]["GH_TOKEN"] == token
        assert token not in args and "GH_TOKEN" not in environ
        if args[-1] == "installation/token":
            assert args[-3:-1] == ["--method", "DELETE"]
            return CompletedProcess(args, revoke_status, b"", b"")
        assert args[-1] == "installation/repositories?per_page=100&page=1"
        return CompletedProcess(args, 0, b'{"repositories":[],"total_count":0}', b"")

    with tempfile.TemporaryDirectory() as directory, patch.dict("os.environ", {
        "MULTICA_CLI_PATH": "multica-test", "MULTICA_GH_PATH": "gh-test",
        "RC1305_REQUIRED_REPOS": "fixture/private", "RC1305_PREFLIGHT_REPO": "fixture/private",
        "RC1305_PREFLIGHT_RUN_ID": "1", "RC1305_PREFLIGHT_CHECK_ID": "2",
        "MULTICA_TOKEN": "ignore-this-token", "RC1305_WORKSPACE_ID": "00000000-0000-4000-8000-000000000000",
    }, clear=True), patch("watch.subprocess.run", side_effect=fake_run):
        path = Path(directory)
        assert publish_cycle(path / "empty.json", NOW, post) == 1
        assert len(calls) == 3 and calls[-1][-1] == "installation/token"
        assert reports[-1]["errors"] == {"cheese-work": "no repositories visible"}

        revoke_status = 1
        assert publish_cycle(path / "revoke-failed.json", NOW, post) == 1
        assert reports[-1]["errors"] == {
            "cheese-work": "no repositories visible", "github-token": "CI watcher token revocation failed",
        }

        revoke_status = 0
        calls.clear()
        try:
            preflight()
        except Failure as error:
            assert str(error) == "preflight: GitHub grant must select all repositories"
        else:
            raise AssertionError("selected repository grant passed preflight")
        assert len(calls) == 2 and calls[-1][-1] == "installation/token"

        with patch("watch.subprocess.run", side_effect=OSError("sensitive details")) as mint:
            assert publish_cycle(path / "mint-failed.json", NOW, post) == 1
            assert mint.call_count == 1
        assert reports[-1]["errors"] == {"cheese-work": "CI watcher token mint failed"}


scenarios = {"credential": test_credential_cycle, "busy": test_busy_repo, "billing": test_idle_billing_prs, "expiry": test_expire_pending, "large": test_large_report}
for scenario in sys.argv[1:] or scenarios:
    scenarios[scenario]()

print("runner incidents and hosted policy passed")
