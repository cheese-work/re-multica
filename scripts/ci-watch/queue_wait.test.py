from datetime import datetime, timedelta, timezone
from pathlib import Path
import runpy

module = runpy.run_path(str(Path(__file__).with_name("queue_wait.py")))
measure, stats, Failure = module["measure"], module["stats"], module["Failure"]
END = datetime(2026, 12, 30, 9, tzinfo=timezone.utc)
START = END - timedelta(hours=24)


def job(wait, age=3600, **extra):
    created = END - timedelta(seconds=age)
    return dict(dict(name="test", labels=["self-hosted", "cheese-x99"], runner_id=1, runner_name="r1",
                     status="completed", created_at=created.isoformat(),
                     started_at=(created + timedelta(seconds=wait)).isoformat(), completed_at=END.isoformat()), **extra)


def gh(route):
    if route.startswith("repos/o/broken/"):
        raise Failure("HTTP 500")
    if "/jobs?" in route:
        assert "filter=all" in route and "/runs/1/" in route
        return [job(wait) for wait in (1, 2, 3, 4, 5, 6, 7, 8, 100, 200)] + [
            job(999, labels=["ubuntu-latest"]),
            job(999, age=90000),
            job(999, runner_id=0, runner_name="", status="completed"),
            job(0, age=300, runner_id=0, runner_name="", status="queued")]
    return [dict(id=1, conclusion="success"), dict(id=2, conclusion="skipped")]


summary, rows = measure(gh, ["o/a"], "cheese-x99", START, END)
assert (summary["jobs"], summary["over_60s"], summary["p50"], summary["p90"], summary["max"]) == (10, 2, 5, 100, 200)
assert summary["still_queued_over_60s"] == 1 and len(rows) == 11 and not summary["errors"]
assert list(summary["by_labels"]) == ["cheese-x99,self-hosted"]
assert stats([]) == dict(jobs=0, over_60s=0, p50=None, p90=None, max=None)
summary, _ = measure(gh, ["o/a", "o/broken"], "cheese-x99", START, END)
assert summary["jobs"] == 10 and list(summary["errors"]) == ["o/broken"]
print("queue wait passed")
