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
    if path == "orgs/cheese-work/repos":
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
        return "accepted"

    assert publish(state, NOW, gh_fixture, post) == 0
    assert len(deliveries) == 1 and len(deliveries[0][1]["incidents"]["refused:billing"]["blocked"]) == 3
    assert publish(state, NOW, gh_fixture, post) == 0 and len(deliveries) == 1
    assert publish(state, NOW, broken, post) == 1 and "cheese-work/two" in deliveries[-1][1]["errors"]
    assert publish(state, NOW + timedelta(minutes=2), healthy, post) == 0
    recovery = deliveries[-1][1]["incidents"]["no-runner:linux,self-hosted"]
    assert not recovery["blocked"] and not recovery["rerun"] and recovery["recovered"][0]["job_id"] == 6
    assert "cheese-work/three:6" not in json.loads(state.read_text())["pending"]

print("runner incidents and hosted policy passed")
