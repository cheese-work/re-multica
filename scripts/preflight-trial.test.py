import importlib.util
import pathlib
import unittest
import json
import tempfile
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("trial", pathlib.Path(__file__).with_name("preflight-trial.py"))
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)

class Trial(unittest.TestCase):
    def test_first_only_and_window(self):
        issue = {"created_at": "2027-01-01T00:00:00Z", "metadata": {}}
        runs = [{"id": "first", "started_at": "2027-01-01T00:01:00Z"},
                {"id": "next", "started_at": "2027-01-01T00:02:00Z"}]
        self.assertTrue(m.eligible(issue, runs, "first", 1798761600, 1799366400, 1798761700))
        self.assertFalse(m.eligible(issue, runs, "next", 1798761600, 1799366400, 1798761800))
        self.assertFalse(m.eligible(issue, runs, "first", 1798761600, 1799366400, 1799366400))

    def test_unknown_and_unreviewed_are_not_false_alarms(self):
        predictions = [{"issue": "a", "check": "repository_read", "status": "missing"},
                       {"issue": "b", "check": "hosts_secrets", "status": "unknown"}]
        labels = [{"issue": "a", "check": "repository_read", "needed": True, "evidence": "card-1"},
                  {"issue": "b", "check": "hosts_secrets", "needed": True, "evidence": "failure-1"}]
        result = m.score(predictions, labels, complete=True)
        self.assertEqual(result["needs_found"], 1)
        self.assertEqual(result["needs"], 2)
        self.assertEqual(result["false_alarms"], 0)
        self.assertEqual(result["result"], "open")
        self.assertEqual(m.score(predictions, labels[:1], complete=True)["result"], "open")

    def test_threshold_and_no_early_pass(self):
        p = [{"issue": str(i), "check": "repository_read", "status": "missing"} for i in range(10)]
        labels = [{**r, "needed": True, "evidence": "card-"+r["issue"]} for r in p]
        self.assertEqual(m.score(p, labels, complete=False)["result"], "open")
        self.assertEqual(m.score(p, labels, complete=True)["result"], "pass")
        labels[0]["needed"] = False
        labels[1]["needed"] = False
        labels[2]["needed"] = False
        labels.extend([{"issue": str(i), "check": "repository_read", "needed": True, "evidence": "card"} for i in range(10, 13)])
        self.assertEqual(m.score(p, labels, complete=True)["result"], "miss")

    def test_record_returns_to_daemon_without_metadata_write(self):
        start, end = "2027-01-01T00:00:00Z", "2027-01-08T00:00:00Z"
        def cli(*args):
            if args[:2] == ("issue", "get"): return {"created_at": start}
            if args[:2] == ("issue", "runs"): return [{"id": "task", "started_at": start}]
            self.fail("preflight must not write issue metadata")
        with patch.object(m, "cli", cli), patch.object(m.time, "time", return_value=m.stamp(start)+1), patch.object(m.preflight, "report", return_value={"observations": []}):
            record = m.record("issue", "task", start, end)
        self.assertEqual(record["issue"], "issue")
        self.assertEqual(record["phase"], "before_provider_turn")

    def test_scorer_reads_predictions_from_log(self):
        start, end = "2027-01-01T00:00:00Z", "2027-01-08T00:00:00Z"
        with tempfile.TemporaryDirectory() as directory:
            for i in range(10):
                r = dict(issue=str(i), start=start, end=end, phase="before_provider_turn",
                         report={"observations": [{"check": "repository_read", "status": "missing"}]})
                pathlib.Path(directory, str(i)+".json").write_text(json.dumps(r))
            audit = dict(start=start, end=end, audit_complete=True,
                         labels=[dict(issue=str(i), check="repository_read", needed=True, evidence="card") for i in range(10)],
                         predictions=[])
            result = m.score_log(directory, audit, m.stamp(end))
        self.assertEqual(result["result"], "pass")
        self.assertEqual(result["issues_checked"], 10)
        self.assertEqual(result["needs_found"], 10)

    def test_failed_probe_never_writes_partial(self):
        def cli(*args):
            if args[:2] == ("issue", "get"): return {"created_at": "2027-01-01T00:00:00Z"}
            if args[:2] == ("issue", "runs"): return [{"id": "task", "started_at": "2027-01-01T00:00:00Z"}]
            self.fail("partial metadata write")
        with patch.object(m, "cli", cli), patch.object(m.time, "time", return_value=1798761601), patch.object(m.preflight, "report", side_effect=RuntimeError):
            with self.assertRaises(RuntimeError):
                m.record("issue", "task", "2027-01-01T00:00:00Z", "2027-01-08T00:00:00Z")

    def test_labels_require_evidence(self):
        with self.assertRaises(ValueError):
            m.score([], [{"issue": "a", "check": "repository_read", "needed": True}], complete=True)

if __name__ == "__main__": unittest.main()
