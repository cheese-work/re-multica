#!/usr/bin/env python3
"""Silent first-provider-launch experiment. CLI-only metadata writes, no model."""
import datetime
import importlib.util
import json
import os
import pathlib
import subprocess
import sys
import time

spec = importlib.util.spec_from_file_location("preflight", pathlib.Path(__file__).with_name("human-preflight.py"))
preflight = importlib.util.module_from_spec(spec)
spec.loader.exec_module(preflight)
KEY = "preflight_trial_v1"
ACCESS = {"repository_read", "github_permissions", "hosts_secrets"}


def stamp(value):
    return datetime.datetime.fromisoformat(value.replace("Z", "+00:00")).timestamp()


def eligible(issue, runs, task, start, end, now):
    if not start <= now < end or end-start != 7*86400:
        return False
    if stamp(issue["created_at"]) < start or KEY in (issue.get("metadata") or {}):
        return False
    started = sorted((r for r in runs if r.get("started_at")),
                     key=lambda r: (stamp(r["started_at"]), r["id"]))
    return bool(started and started[0]["id"] == task and stamp(started[0]["started_at"]) >= start)


def cli(*args):
    p = subprocess.run([os.environ["MULTICA_CLI_PATH"], *args, "--output", "json"],
                       capture_output=True, text=True, timeout=3)
    if p.returncode:
        raise RuntimeError("CLI read/write failed (exit %s)" % p.returncode)
    return json.loads(p.stdout)


def record(issue_id, task, start, end):
    issue = cli("issue", "get", issue_id, "--compact")
    runs = cli("issue", "runs", issue_id)
    now = time.time()
    if not eligible(issue, runs, task, stamp(start), stamp(end), now):
        return
    result = preflight.report(issue_id, single=True)
    value = dict(version=1, issue=issue_id, task=task, observed_at=now,
                 completed_at=time.time(), start=start, end=end,
                 phase="before_provider_launch", report=result)
    # One write after the complete report; the daemon never sends output to a model.
    cli("issue", "metadata", "set", issue_id, "--key", KEY,
        "--type", "string", "--value", json.dumps(value))


def score(predictions, labels, complete=False):
    """Audit one access check per issue; absence of an audited label is unknown."""
    outcomes = {}
    for r in labels:
        key = (r["issue"], r["check"])
        if r["check"] not in ACCESS or type(r.get("needed")) is not bool or not r.get("evidence") or key in outcomes:
            raise ValueError("Each access label needs a unique issue/check, boolean needed and evidence ID")
        outcomes[key] = r["needed"]
    alarms = {(r["issue"], r["check"]) for r in predictions
              if r["check"] in ACCESS and r["status"] == "missing"}
    needs = {k for k, needed in outcomes.items() if needed}
    found = len(needs & alarms)
    false = len({k for k in alarms if outcomes.get(k) is False})
    unreviewed = len(alarms - outcomes.keys())
    recall = found / len(needs) if needs else None
    false_rate = false / len(alarms) if alarms and not unreviewed else None
    state = "open" if not complete or len(needs) < 10 or unreviewed else (
        "pass" if recall >= .5 and (false_rate or 0) <= .2 else "miss")
    return dict(needs=len(needs), needs_found=found, false_alarms=false,
                issues_checked=len({r["issue"] for r in predictions}),
                alarms=len(alarms), unreviewed_alarms=unreviewed,
                recall=recall, false_alarm_rate=false_rate, result=state)


if __name__ == "__main__":
    try:
        if len(sys.argv) == 6 and sys.argv[1] == "record":
            record(*sys.argv[2:])
        elif len(sys.argv) == 3 and sys.argv[1] == "score":
            data = json.loads(pathlib.Path(sys.argv[2]).read_text())
            print(json.dumps(score(data["predictions"], data["labels"],
                                   complete=data.get("audit_complete") is True and stamp(data["end"])-stamp(data["start"]) == 7*86400 and time.time() >= stamp(data["end"])), indent=2))
        else:
            sys.exit("Usage: preflight-trial.py record ISSUE TASK START END | score AUDITED.json")
    except Exception:
        # Never echo subprocess output: credentials and issue text may be in it.
        sys.exit("preflight trial failed; no clearance or completed observation is implied")
