import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).with_name("review-queue.py")

FAKE_CLI = """#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys

args = sys.argv[1:]
fixture = json.loads(Path(os.environ["QUEUE_FIXTURE"]).read_text())
if args[:2] == ["workflow", "list"]:
    if fixture.get("workflow_read_failure"):
        sys.exit(1)
    print(json.dumps(fixture["workflows"]))
elif args[:2] == ["pr", "list"]:
    if fixture.get("read_failure"):
        sys.exit(1)
    repo = args[args.index("--repo") + 1]
    print(json.dumps(fixture["repos"][repo]))
elif args[:2] == ["issue", "get"]:
    print(json.dumps(fixture["issue"]))
elif args[:2] == ["issue", "status"]:
    Path(os.environ["PROMOTION"]).write_text(json.dumps(args))
else:
    sys.exit(2)
"""


def pr(number, workflow="Build", draft=False):
    return {
        "number": number, "author": {"login": "contributor"}, "state": "OPEN",
        "isDraft": draft, "headRefOid": "a" * 40, "closedAt": None,
        "labels": [], "reviews": [], "comments": [],
        "statusCheckRollup": [{
            "workflowName": workflow, "name": "tests", "conclusion": "SUCCESS",
            "startedAt": "2026-12-29T00:00:00Z", "completedAt": "2026-12-29T00:01:00Z",
        }],
    }


class ReviewQueueTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        path = Path(directory.name)
        cli = path / "cli"
        cli.write_text(FAKE_CLI)
        cli.chmod(0o700)
        self.fixture_file = path / "fixture.json"
        self.promotion = path / "promotion.json"
        self.env = dict(os.environ, MULTICA_GH_PATH=str(cli), MULTICA_CLI_PATH=str(cli),
                        QUEUE_FIXTURE=str(self.fixture_file), PROMOTION=str(self.promotion))
        self.fixture = {
            "workflows": [{"name": "Build", "state": "active"}],
            "repos": {"org/a": [pr(1), pr(2), pr(3)], "org/b": [pr(4)]},
            "issue": {"id": "test-id", "status": "backlog", "assignee_id": "worker"},
        }

    def run_check(self, repo="org/a", workflow="Build", promote=True):
        self.fixture_file.write_text(json.dumps(self.fixture))
        args = [sys.executable, str(SCRIPT), repo, "--cap", "3", "--workflow", workflow,
                "--reviewer-login", "reviewer-bot"]
        if promote:
            args += ["--promote", "TEST-1"]
        return subprocess.run(args, env=self.env, capture_output=True, text=True, check=False)

    def test_hold_is_repo_specific_and_releases_after_exact_head_verdict(self):
        held = self.run_check()
        self.assertEqual(held.returncode, 3, held.stderr)
        self.assertFalse(self.promotion.exists())

        allowed = self.run_check(repo="org/b")
        self.assertEqual(allowed.returncode, 0, allowed.stderr)
        self.assertEqual(json.loads(self.promotion.read_text())[:4],
                         ["issue", "status", "test-id", "todo"])
        self.promotion.unlink()

        comments = self.fixture["repos"]["org/a"][0]["comments"]
        verdict = {
            "author": {"login": "reviewer-bot"}, "createdAt": "2026-12-29T00:02:00Z",
            "body": f"Reviewer (model) reviewed {'b' * 40}: CHANGES NEEDED",
        }
        comments.append(verdict)
        self.assertEqual(self.run_check().returncode, 3)
        self.assertFalse(self.promotion.exists())

        verdict["body"] = f"Reviewer (model) reviewed {'a' * 40}: CHANGES NEEDED"
        released = self.run_check()
        self.assertEqual(released.returncode, 0, released.stderr)
        self.assertEqual(len(json.loads(released.stdout)["open_waiting"]), 2)
        self.assertTrue(self.promotion.exists())

    def test_unknown_workflow_refuses_promotion_even_with_no_prs(self):
        for rows in ([pr(1), pr(2), pr(3)], []):
            with self.subTest(open_prs=len(rows)):
                self.fixture["repos"]["org/a"] = rows
                result = self.run_check(workflow="Wrong")
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("missing active workflows: Wrong", result.stderr)
                self.assertFalse(self.promotion.exists())

    def test_green_unlabeled_drafts_hold_new_work_at_the_cap(self):
        self.fixture["repos"]["org/a"] = [pr(n, draft=True) for n in range(1, 4)]
        held = self.run_check()
        self.assertEqual(held.returncode, 3, held.stderr or held.stdout)
        self.assertEqual([row["pr"] for row in json.loads(held.stdout)["open_waiting"]],
                         [1, 2, 3])
        self.assertFalse(self.promotion.exists())

    def test_draft_without_workflow_checks_does_not_count_or_block_promotion(self):
        unfinished = pr(3, draft=True)
        unfinished["statusCheckRollup"] = []
        self.fixture["repos"]["org/a"] = [pr(1, draft=True), pr(2, draft=True), unfinished]
        allowed = self.run_check()
        self.assertEqual(allowed.returncode, 0, allowed.stderr)
        self.assertEqual([row["pr"] for row in json.loads(allowed.stdout)["open_waiting"]],
                         [1, 2])
        self.assertTrue(self.promotion.exists())

    def test_missing_pr_check_and_read_failure_leave_work_parked(self):
        self.fixture["repos"]["org/a"][0]["statusCheckRollup"] = []
        missing = self.run_check()
        self.assertEqual(missing.returncode, 1, missing.stderr)
        self.assertIn("PR #1: missing checks for Build", missing.stderr)
        self.fixture["read_failure"] = True
        self.assertEqual(self.run_check().returncode, 1)
        self.fixture["read_failure"] = False
        self.fixture["workflow_read_failure"] = True
        self.assertEqual(self.run_check().returncode, 1)
        self.assertFalse(self.promotion.exists())

    def test_read_only_check_and_already_promoted_issue_perform_no_write(self):
        allowed = self.run_check(repo="org/b", promote=False)
        self.assertEqual(allowed.returncode, 0, allowed.stderr)
        self.fixture["issue"]["status"] = "todo"
        already_promoted = self.run_check(repo="org/b")
        self.assertEqual(already_promoted.returncode, 1, already_promoted.stderr)
        self.assertFalse(self.promotion.exists())


if __name__ == "__main__":
    unittest.main()
