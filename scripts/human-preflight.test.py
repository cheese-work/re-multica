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
    def test_every_check_accepts_positive_and_negative_receipts(self):
        for state in ["present", "missing"]:
            facts = {key: {"status": state, "reason": "dated probe"} for key in
                     ["github_permissions", "hosts_secrets", "runtime_reviewer", "merge_effect"]}
            result = m.evaluate({"id": "x"}, [], facts)
            self.assertEqual([x["status"] for x in result[2:6]], [state]*4)

    def test_helper_failure_is_unknown(self):
        self.assertEqual(m.failure_status(128, "helper: HTTP 502; could not read Username"), "unknown")

    def test_empty_scopes_and_null_metadata(self):
        class Fake:
            def command(self, args): return "x-oauth-scopes: ", "present"
        agents = [{"id": "a", "model": "gpt", "runtime_id": "r"}]
        runtimes = [{"id": "r", "status": "online", "metadata": None}]
        with patch.dict(m.os.environ, {"MULTICA_GH_PATH": "fixture"}):
            facts = m.collect(Fake(), {"assignee_id": "a"}, [], agents, runtimes)
        self.assertEqual(facts["github_permissions"]["status"], "unknown")

    def test_null_project(self):
        class Fake:
            deadline = m.time.monotonic() + 9
            def command(self, args): return None, "unknown"
            def read(self, *args):
                if args[:2] == ("issue", "get"): return {"id": "x", "project_id": None}
                if args[:2] == ("project", "resource"):
                    self.assert_no_null = all(isinstance(x, str) for x in args)
                    if not self.assert_no_null: raise TypeError("null argv")
                return []
        with patch.object(m, "Probes", Fake):
            self.assertTrue(m.report("x")["report_only"])

    def test_git_and_ssh_denial(self):
        self.assertEqual(m.failure_status(128, "fatal: Authentication failed"), "missing")
        self.assertEqual(m.failure_status(255, "Permission denied (publickey)."), "missing")
        self.assertEqual(m.failure_status(128, "HTTP 502"), "unknown")
        self.assertEqual(m.failure_status(128, "Repository not found"), "unknown")

    def test_live_probes_have_both_outcomes(self):
        class Fake:
            def __init__(self, state): self.state = state
            def command(self, args):
                if "user" in args: return "x-oauth-scopes: " + ("repo, workflow" if self.state == "present" else "read:user"), "present"
                return None, self.state
        for state in ["present", "missing"]:
            text = "Preflight host: fixture\nPreflight secret: PREFLIGHT_FIXTURE\nPreflight workflows: yes\nPreflight merge: " + ("no-deploy" if state == "present" else "approval-required")
            agents = [{"id": "a", "model": "gpt-6", "runtime_id": "r"}, {"name": "ReviewMan", "model": "claude", "runtime_id": "r"}]
            runtimes = [{"id": "r", "status": "online", "metadata": {"quota_remaining": 1 if state == "present" else 0}}]
            with patch.dict(m.os.environ, {"MULTICA_GH_PATH": "fixture-gh", "PREFLIGHT_FIXTURE": "set" if state == "present" else ""}):
                facts = m.collect(Fake(state), {"description": text, "assignee_id": "a"}, [], agents, runtimes)
            self.assertEqual({k: v["status"] for k,v in facts.items() if k != "runtime_reviewer"}, {k: state for k in facts if k != "runtime_reviewer"})
            self.assertEqual(facts["runtime_reviewer"]["status"], "unknown")

    def test_reviewer_role_survives_display_name_changes(self):
        class Fake:
            def command(self, args): return None, "unknown"

        for name, eligible in [
            ("ReviewMan", True), ("Judge-ernaut (ReviewMan)", True),
            ("Captain Lead", True), ("Nick Query (Captain Lead)", True),
            ("ReviewMan 2", False), ("Judge (ReviewMan) 2", False),
            ("Judge (ReviewMan 2)", False), ("Judge (Designer)", False),
            ("", False), (None, False),
        ]:
            for status in ["online", "offline"]:
                with self.subTest(name=name, status=status):
                    agents = [
                        {"id": "author", "model": "gpt-6", "runtime_id": "author-runtime"},
                        {"id": "reviewer", "name": name, "model": "claude",
                         "runtime_id": "reviewer-runtime"},
                    ]
                    runtimes = [
                        {"id": "author-runtime", "status": "online"},
                        {"id": "reviewer-runtime", "status": status},
                    ]
                    facts = m.collect(Fake(), {"assignee_id": "author"}, [], agents, runtimes)
                    result = facts["runtime_reviewer"]
                    self.assertEqual(result["status"],
                                     "missing" if eligible and status == "offline" else "unknown")
                    self.assertEqual("runtime unavailable" in result["reason"],
                                     eligible and status == "offline")
                    self.assertEqual("unreported availability/quota" in result["reason"],
                                     eligible and status == "online")
                    self.assertEqual("No eligible reviewer runtime receipt" in result["reason"],
                                     not eligible)

    def test_parent_aggregation_and_unstaged_children(self):
        class Fake:
            deadline = m.time.monotonic() + 9
            def read(self, *args):
                if args[:2] == ("issue", "children"):
                    return {"stages": [], "unstaged": [{"id": "child"}]}
                if args[0] in ("project", "agent", "runtime"):
                    return []
                return {"id": args[2], "project_id": "project"}
            def command(self, args):
                return None, "unknown"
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
