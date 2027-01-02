from contextlib import redirect_stderr, redirect_stdout
from datetime import datetime, timedelta, timezone
import io
import json
import os
from pathlib import Path
import re
import runpy

module = runpy.run_path(str(Path(__file__).with_name("queue_wait.py")))
measure, stats, Failure = module["measure"], module["stats"], module["Failure"]
END = datetime(2026, 12, 30, 9, tzinfo=timezone.utc)
START = END - timedelta(hours=24)


def job(wait, age=3600, **extra):
    created = END - timedelta(seconds=age)
    return dict(dict(name="test", labels=["self-hosted", "cheese-x99"], runner_id=1, runner_name="r1",
                     status="completed", conclusion="success", created_at=created.isoformat(),
                     started_at=(created + timedelta(seconds=wait)).isoformat(), completed_at=END.isoformat()), **extra)


def gh(route):
    if route.startswith("repos/o/broken/"):
        raise Failure("HTTP 500")
    if "/jobs?" in route:
        assert "filter=all" in route and "/runs/1/" in route
        return [job(wait) for wait in (1, 2, 3, 4, 5, 6, 7, 8, 100, 200)] + [
            job(999, labels=["ubuntu-latest"]),
            job(999, age=90000),
            job(999, runner_id=0, runner_name="", conclusion="skipped"),
            job(0, age=300, runner_id=0, runner_name="", status="queued", conclusion=None,
                started_at=None, completed_at=None)]
    return [dict(id=1, conclusion="success", status="completed", updated_at=END.isoformat()),
            dict(id=2, conclusion="skipped", status="completed", updated_at=END.isoformat())]


summary, rows = measure(gh, ["o/a"], "cheese-x99", START, END)
assert (summary["jobs"], summary["over_60s"], summary["p50"], summary["p90"], summary["max"]) == (10, 2, 5, 100, 200)
assert summary["still_queued_over_60s"] == 1 and len(rows) == 11 and not summary["errors"]
assert list(summary["by_labels"]) == ["cheese-x99,self-hosted"]
assert stats([]) == dict(jobs=0, over_60s=0, p50=None, p90=None, max=None)
summary, _ = measure(gh, ["o/a", "o/broken"], "cheese-x99", START, END)
assert summary["jobs"] == 10 and list(summary["errors"]) == ["o/broken"]


def history(age_days, updated=END, status="completed"):
    """One fast run of today and one slow job in a run first created age_days before the window."""
    old = START - timedelta(days=age_days)

    def fake(route):
        if "/runs/1/jobs" in route:
            return [job(2)]
        if "/runs/2/jobs" in route:
            return [job(200)]
        low, high = (datetime.fromisoformat(value.replace("Z", "+00:00"))
                     for value in re.search(r"created=([^&]+)", route)[1].split(".."))
        runs = [(1, START + timedelta(hours=1), END, "completed"), (2, old, updated, status)]
        return [dict(id=key, conclusion="success" if state == "completed" else None, status=state,
                     updated_at=changed.isoformat())
                for key, created, changed, state in runs if low <= created <= high]

    return fake


# A rerun can defer dependent jobs into the window long after the original run.
for age in (1, 25 / 24, 29, 32, 64):
    summary, _ = measure(history(age), ["o/a"], "cheese-x99", START, END)
    assert (summary["jobs"], summary["p90"]) == (2, 200), age

# Equivalent bounds yield the same GitHub query and exactly the same sample.
queries = []


def capture_history(route):
    queries.append(route)
    return history(1)(route)


utc_result = measure(capture_history, ["o/a"], "cheese-x99", START, END)
utc_queries = queries.copy()
queries.clear()
offset = timezone(timedelta(hours=7))
offset_result = measure(capture_history, ["o/a"], "cheese-x99", START.astimezone(offset), END.astimezone(offset))
assert queries == utc_queries and offset_result == utc_result and utc_result[0]["p90"] == 200


# Unserved terminal outcomes, current queue and pickups are distinct populations.
def queue_outcomes(route):
    if "/jobs?" in route:
        return [job(2),
                job(0, name="age-out", runner_id=0, runner_name="", started_at=None, conclusion="cancelled"),
                job(0, name="conditional skip", runner_id=0, runner_name="", conclusion="skipped"),
                job(0, name="queued", runner_id=0, runner_name="", status="queued", conclusion=None,
                    started_at=None, completed_at=None)]
    return [dict(id=1, conclusion="cancelled", status="completed", updated_at=END.isoformat())]


summary, rows = measure(queue_outcomes, ["o/a"], "cheese-x99", START, END)
assert (summary["jobs"], summary["p90"], summary["still_queued_over_60s"]) == (1, 2, 1)
assert summary["runnerless_terminal"] == {"cancelled": 1}
assert summary["by_labels"]["cheese-x99,self-hosted"]["runnerless_terminal"] == {"cancelled": 1}
assert {(row["job"], row["conclusion"]) for row in rows} == {("test", "success"), ("age-out", "cancelled"), ("queued", None)}


# Jobs are not read for a run that finished before the window; an unfinished one is read.
before = START - timedelta(hours=1)
assert measure(history(5, updated=before), ["o/a"], "cheese-x99", START, END)[0]["jobs"] == 1
assert measure(history(5, updated=before, status="in_progress"), ["o/a"], "cheese-x99", START, END)[0]["jobs"] == 2


# A partial rerun repeats an earlier execution under a new creation time.
def copied(route):
    if "/jobs?" in route:
        original = job(30, age=7200, completed_at=(END - timedelta(seconds=7000)).isoformat())
        return [original, dict(original, created_at=(END - timedelta(seconds=600)).isoformat())]
    return [dict(id=1, conclusion="success", status="completed", updated_at=END.isoformat())]


summary, _ = measure(copied, ["o/a"], "cheese-x99", START, END)
assert (summary["jobs"], summary["p90"]) == (1, 30)

main = module["main"]


def listed(name, private=True, **extra):
    return dict(dict(full_name=name, private=private, archived=False, disabled=False), **extra)


def run_main(inventory, *extra, required="o/a o/b"):
    def fake(route):
        if route.startswith("orgs/"):
            if inventory is None:
                raise Failure("HTTP 403")
            return inventory
        return ([job(200 if route.startswith("repos/o/b/") else 2)]
                if "/jobs?" in route else [dict(id=1, conclusion="success", status="completed", updated_at=END.isoformat())])

    main.__globals__["api"] = fake
    os.environ["RC1305_REQUIRED_REPOS"] = required
    out = io.StringIO()
    with redirect_stdout(out), redirect_stderr(io.StringIO()):
        try:
            code = main(["--end", END.isoformat(), *extra])
        except SystemExit as stop:
            code = stop.code
    return code, json.loads(out.getvalue() or "{}")


code, summary = run_main([listed("o/a")])
assert code == 2 and summary["errors"] == {"o/b": "missing from GitHub repository inventory"}
code, summary = run_main([listed("o/a"), listed("o/b"), listed("o/public", private=False)])
assert code == 0 and summary["repos"] == 2 and summary["p90"] == 200 and not summary["errors"]
for state in ("archived", "disabled"):
    code, summary = run_main([listed("o/a"), listed("o/b", **{state: True})])
    assert code == 2 and summary["p90"] == 2 and list(summary["errors"]) == ["o/b"], state
assert run_main(None)[0] == 2
# With no private repository visible, the missing names still reach the JSON.
code, summary = run_main([])
assert code == 2 and sorted(summary["errors"]) == ["cheese-work", "o/a", "o/b"] and summary["jobs"] == 0
code, summary = run_main(None, "--repo", "o/a")
assert code == 0 and summary["repos"] == 1
for hours in ("0", "-24", "nan", "inf"):
    assert run_main(None, "--repo", "o/a", "--hours", hours) == (2, {}), hours
print("queue wait passed")
