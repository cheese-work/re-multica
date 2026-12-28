#!/usr/bin/env python3
"""Silent first-provider-turn experiment. Operator-only host logs, no model."""
import datetime
import importlib.util
import json
import os
import pathlib
import subprocess
import socket
import sys
import time

spec = importlib.util.spec_from_file_location("preflight", pathlib.Path(__file__).with_name("human-preflight.py"))
preflight = importlib.util.module_from_spec(spec)
spec.loader.exec_module(preflight)
ACCESS = {"repository_read", "github_permissions", "hosts_secrets"}


def stamp(value):
    return datetime.datetime.fromisoformat(value.replace("Z", "+00:00")).timestamp()


def eligible(issue, runs, task, start, end, now):
    if not start <= now < end or end-start != 7*86400:
        return False
    if stamp(issue["created_at"]) < start:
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
                 daemon_host=socket.gethostname(), agent_id=os.environ.get("MULTICA_AGENT_ID"),
                 completed_at=time.time(), start=start, end=end,
                 phase="before_provider_turn", report=result)
    return value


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


def score_log(directory, audit, now):
    predictions, issues = [], set()
    for path in sorted(pathlib.Path(directory).glob("*.json")):
        record = json.loads(path.read_text())
        # A directory is dedicated to one window/project. Reject mixed trials.
        if (record["start"], record["end"], record["phase"]) != (audit["start"], audit["end"], "before_provider_turn"):
            raise ValueError("Log window or phase does not match the audit")
        if record["issue"] in issues:
            raise ValueError("Duplicate issue in trial log")
        issues.add(record["issue"])
        predictions.extend(dict(issue=record["issue"], check=r["check"], status=r["status"])
                           for r in record["report"].get("observations", []))
    complete = (audit.get("audit_complete") is True and
                stamp(audit["end"])-stamp(audit["start"]) == 7*86400 and now >= stamp(audit["end"]))
    result = score(predictions, audit["labels"], complete=complete)
    result["issues_checked"] = len(issues)
    return result


if __name__ == "__main__":
    try:
        if len(sys.argv) == 6 and sys.argv[1] == "record":
            value = record(*sys.argv[2:])
            if value is not None:
                print(json.dumps(value))
        elif len(sys.argv) == 4 and sys.argv[1] == "score":
            audit = json.loads(pathlib.Path(sys.argv[3]).read_text())
            print(json.dumps(score_log(sys.argv[2], audit, time.time()), indent=2))
        else:
            sys.exit("Usage: preflight-trial.py record ISSUE TASK START END | score LOG_DIRECTORY AUDITED.json")
    except Exception:
        # Never echo subprocess output: credentials and issue text may be in it.
        sys.exit("preflight trial failed; no clearance or completed observation is implied")
