import importlib.util
import unittest
from pathlib import Path
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("batch", Path(__file__).with_name("issue-estimate-batch.py"))
b = importlib.util.module_from_spec(spec)
spec.loader.exec_module(b)


def raw(i, started=True, done=False, metadata=None):
    return dict(id=i, project_id="p", metadata=metadata or {},
                runs=[dict(started_at="2026-01-01T00:00:00Z",
                           completed_at="2026-01-01T01:00:00Z")] if started else [],
                events=[dict(at="2026-01-01T02:00:00Z", to="done")] if done else [])


class Batch(unittest.TestCase):
    def test_started_done_and_already_recorded_selection(self):
        old = dict(version=1, first_run=0, recorded_at=0,
                   forecast={m: dict(status="not enough data") for m in b.e.METRICS},
                   actual=dict(agent_hours=None, elapsed_hours=None), done=None)
        scored = dict(old, actual=dict(agent_hours=1, elapsed_hours=2), done=1)
        source = [raw("unstarted", False), raw("new"), raw("done", done=True),
                  raw("pending", metadata={b.e.KEY: old}),
                  raw("score", done=True, metadata={b.e.KEY: old}),
                  raw("recorded", done=True, metadata={b.e.KEY: scored})]
        plan, report = b.plan(source, 100)
        self.assertEqual([i for i, _ in plan], ["done", "new", "score"])
        self.assertEqual(dict(plan)["score"]["forecast"], old["forecast"])
        self.assertEqual(report["agent_hours"]["n"], 0)

    def test_invalid_metadata_aborts_before_any_write(self):
        with patch.object(b.e, "collect", return_value=[raw("new"), raw("bad", metadata={b.e.KEY: "broken"})]), patch.object(b.e, "cli") as cli:
            with self.assertRaises(ValueError):
                b.run(["p"], True)
            cli.assert_not_called()

    def test_failure_is_visible_and_retry_keeps_frozen_forecast(self):
        source = [raw("a"), raw("b")]
        writes = []
        def fail(*args):
            writes.append(args)
            if args[3] == "b":
                raise ValueError("denied")
        with patch.object(b.e, "collect", return_value=source), patch.object(b.e, "cli", side_effect=fail):
            with self.assertRaisesRegex(ValueError, r'"completed": \["a"\]'):
                b.run(["p"], True)
        self.assertEqual(len(writes), 2)

    def test_summary_uses_stored_forecast_not_replayed_forecast(self):
        old = dict(version=1, recorded_at=1, forecast={
            "agent_hours": dict(p50=2, p80=3), "elapsed_hours": {}},
            actual=dict(agent_hours=None, elapsed_hours=None))
        changes, report = b.plan([raw("scored", done=True, metadata={b.e.KEY: old})], 100)
        self.assertEqual(report["agent_hours"]["n"], 1)
        self.assertEqual(report["agent_hours"]["p80_coverage"], 1)
        self.assertEqual(report["agent_hours"]["median_miss_factor"], 2)
        source = raw("scored", done=True, metadata={b.e.KEY: dict(changes)["scored"]})
        self.assertEqual(b.plan([source], 200)[0], [])


if __name__ == "__main__":
    unittest.main()
