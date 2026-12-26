import importlib.util
import json
import unittest
from unittest.mock import patch
from pathlib import Path
spec = importlib.util.spec_from_file_location("estimate", Path(__file__).with_name("issue-estimate.py"))
e = importlib.util.module_from_spec(spec)
spec.loader.exec_module(e)


def row(i, start=None, done=None, value=1, project="a"):
    return dict(id=str(i), project_id=project, first=start if start is not None else i*10,
                done=done if done is not None else i*10+2,
                agent_hours=value, elapsed_hours=value)


class Estimates(unittest.TestCase):
    def test_future_and_other_project_do_not_train(self):
        past = [row(i) for i in range(20)]
        target = row(100, start=300)
        a = e.forecast(target, past, [])
        self.assertEqual(a, e.forecast(target, past+[row(80, done=300, value=1000),
                                                    row(90, done=299, project="b")], []))
        self.assertEqual(a["agent_hours"]["p80"], 1)
        self.assertEqual(e.forecast(target, past[:19], [])["agent_hours"],
                         {"status": "not enough data", "n": 19})

    def test_only_matured_misses_calibrate(self):
        past = [row(i) for i in range(40)]
        target = row(100, start=500)
        scored = [(row(i, value=3), {m: {"base": 1, "p50": 1, "p80": 1} for m in e.METRICS})
                  for i in range(20)]
        a = e.forecast(target, past, scored)
        self.assertEqual(a["agent_hours"]["p80"], 3)
        scored.append((row(90, done=501, value=10000), scored[0][1]))
        self.assertEqual(a, e.forecast(target, past, scored))

    def test_correct_calibration_does_not_undo_itself(self):
        past = [row(i) for i in range(40)]
        target = row(100, start=500)
        scored = [(row(i, value=3), {m: {"base": 1, "p50": 3, "p80": 3}
                                   for m in e.METRICS}) for i in range(20)]
        result = e.forecast(target, past, scored)
        for metric in e.METRICS:
            self.assertEqual(result[metric]["p50"], 3)
            self.assertEqual(result[metric]["p80"], 3)
            self.assertEqual(result[metric]["base"], 1)

    def test_interval_union_and_clip(self):
        raw = dict(id="x", project_id="a", events=[dict(at="2026-01-01T03:00:00Z", to="done")],
                   runs=[dict(started_at="2026-01-01T00:00:00Z", completed_at="2026-01-01T02:00:00Z"),
                         dict(started_at="2026-01-01T01:00:00Z", completed_at="2026-01-01T04:00:00Z")])
        x = e.normalize(raw)
        self.assertEqual(x["agent_hours"], 3)
        self.assertEqual(x["elapsed_hours"], 3)
        raw["runs"][0]["completed_at"] = None
        self.assertIsNone(e.normalize(raw)["agent_hours"])

    def test_record_preserves_forecast_and_failure_is_not_success(self):
        rows = [row(i) for i in range(70)]
        old = dict(version=1, forecast={"agent_hours": {"p50": 42, "p80": 80}}, first_run=0)
        calls = []
        def fake(*args):
            calls.append(args)
            return {e.KEY: json.dumps(old)} if "list" in args else {}
        with patch.object(e, "cli", fake):
            result = e.record(rows, "69", True)
        self.assertEqual(result["forecast"]["agent_hours"]["p50"], 42)
        self.assertEqual(result["actual"]["agent_hours"], 1)
        self.assertIn("set", calls[-1])
        rows[-1].update(done=None, agent_hours=None, elapsed_hours=None)
        with patch.object(e, "cli", return_value={e.KEY: json.dumps(result)}):
            self.assertEqual(e.record(rows, "69", False)["actual"]["agent_hours"], 1)
        with patch.object(e, "cli", side_effect=ValueError("denied")):
            with self.assertRaisesRegex(ValueError, "denied"):
                e.record(rows, "69", True)

    def test_unshipped_metric_stays_locked_even_if_later_replay_passes(self):
        rows = [row(i) for i in range(70)]
        passed = {"metrics": {m: {"pass": True} for m in e.METRICS}}
        estimate = {m: dict(p50=1, p80=2) for m in e.METRICS}
        with patch.object(e, "cli", return_value={}), patch.object(e, "replay", return_value=(passed, [(rows[-1], estimate)])):
            result = e.record(rows, "69", False)
        self.assertEqual(result["forecast"]["elapsed_hours"], {"status": "replay gate failed"})
        self.assertEqual(result["forecast"]["agent_hours"]["p80"], 2)

    def test_collection_paginates_and_rejects_duplicates(self):
        pages = [dict(issues=[dict(id="x", project_id="a")], has_more=True),
                 dict(issues=[dict(id="y", project_id="a")], has_more=False)]
        def fake(*args):
            if "list" in args:
                return pages[int(args[args.index("--offset")+1])]
            return []
        with patch.object(e, "cli", fake):
            self.assertEqual(len(e.collect(["a"])), 2)
        pages[1]["issues"][0]["id"] = "x"
        with patch.object(e, "cli", fake):
            with self.assertRaisesRegex(ValueError, "duplicate"):
                e.collect(["a"])

    def test_replay_never_scores_unfinished(self):
        rows = [row(i) for i in range(70)]
        rows.append(dict(id="open", project_id="a", first=800, done=None,
                         agent_hours=None, elapsed_hours=None))
        result, _ = e.replay(rows)
        self.assertEqual(result["open"], 1)
        self.assertFalse(result["metrics"]["agent_hours"]["pass"])
        self.assertEqual(result["metrics"]["agent_hours"]["p80_coverage"], 1)

if __name__ == "__main__": unittest.main()
