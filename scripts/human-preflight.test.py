import importlib.util
import pathlib
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("preflight", pathlib.Path(__file__).with_name("human-preflight.py"))
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)

class Checks(unittest.TestCase):
    def test_blockers(self):
        r = m.evaluate({"id": "x", "blocked_by": [{"id": "b", "closed": False}]}, [])
        self.assertEqual(r[0]["status"], "missing")
        self.assertEqual(r[0]["waiting_step"], "dependent work")
    def test_repository(self):
        self.assertEqual(m.evaluate({"id": "x"}, [])[1]["status"], "missing")
    def test_permissions_are_not_proven_by_clone(self):
        self.assertEqual(m.evaluate({"id": "x"}, ["repo"])[2]["status"], "unknown")
    def test_host_presence_is_not_operation_permission(self):
        self.assertEqual(m.evaluate({"id": "x"}, [])[3]["status"], "unknown")
    def test_quota_not_guessed(self):
        self.assertEqual(m.evaluate({"id": "x"}, [])[4]["status"], "unknown")
    def test_deployment_not_guessed(self):
        self.assertEqual(m.evaluate({"id": "x"}, [])[5]["status"], "unknown")
    def test_human_declaration(self):
        for text, expected in [("", "missing"), ("Human needed: none", "present"),
                               ("Human needed: design", "missing"),
                               ("Human needed: none\nHuman needed: device", "unknown")]:
            self.assertEqual(m.evaluate({"id": "x", "description": text}, [])[6]["status"], expected)
    def test_parent_aggregation_and_unstaged_children(self):
        class Fake:
            deadline = m.time.monotonic() + 9
            def read(self, *args):
                if args[:2] == ("issue", "children"):
                    return {"stages": [], "unstaged": [{"id": "child"}]}
                if args[0] == "project":
                    return []
                return {"id": args[2], "project_id": "project"}
            def command(self, args):
                raise AssertionError("No remote configured")
        with patch.object(m, "Probes", Fake):
            r = m.report("root")
        self.assertEqual(r["coverage"], "whole parent")
        self.assertEqual(r["observations"][0]["issues"], ["child", "root"])

    def test_transient_denials_unknown(self):
        for code in [1, 2, 4, 5, 124]:
            self.assertEqual(m.failure_status(code), "unknown")
        self.assertEqual(m.failure_status(3), "missing")

if __name__ == "__main__":
    unittest.main()
