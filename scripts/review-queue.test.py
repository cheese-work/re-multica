import datetime as dt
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
    if fixture.get("status_locked"):
        sys.exit("workflow_step_moved")
    Path(os.environ["PROMOTION"]).write_text(json.dumps(args))
elif args[:2] == ["issue", "list"]:
    if "--metadata" in args:
        if fixture.get("submission_read_failure"):
            sys.exit(1)
        head = args[args.index("--metadata") + 1].split("=", 1)[1]
        issues = [issue for issue in fixture["submissions"]
                  if issue["metadata"]["submission_revision"] == head]
    else:
        issues = [fixture["issue"]]
    print(json.dumps({"issues": issues, "has_more": False}))
elif args[:3] == ["project", "workflow", "get"]:
    print(json.dumps(fixture["workflow"]))
elif args[:2] == ["issue", "pull-requests"]:
    links = fixture.get("linked", [])
    if args[2] in fixture["intake_links"]:
        links = fixture["intake_links"][args[2]]
    print(json.dumps({"pull_requests": links}))
elif args[:2] == ["pr", "view"]:
    print(json.dumps(fixture["repos"]["org/a"][0]))
elif args[:2] == ["issue", "runs"]:
    print(json.dumps(fixture.get("runs", [])))
elif args[:3] == ["issue", "comment", "list"]:
    print("[]")
elif args[:3] == ["issue", "comment", "add"]:
    path = Path(os.environ["PROMOTION"])
    posts = json.loads(path.read_text()) if path.exists() else {}
    key = args[args.index("--idempotency-key") + 1]
    content = Path(args[args.index("--content-file") + 1]).read_text()
    if key in posts:
        assert posts[key] == content
    posts[key] = content
    path.write_text(json.dumps(posts))
    target = content.split("mention://agent/", 1)[1].split(")", 1)[0]
    status = "blocked" if target == fixture.get("blocked_agent") else "queued"
    print(json.dumps({"id": "posted-comment", "trigger_outcomes": [{
        "target_id": target, "status": status, "reason_code": status
    }]}))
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
        self.workdir = path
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

        self.fixture.update(submissions=[], intake_links={})
        for repo, numbers in (("org/a", (1, 2, 3)), ("org/b", (4,))):
            for number in numbers:
                self.record_submission(repo, number)

    def record_submission(self, repo, number):
        issue_id = f"submission-{number}"
        url = f"https://github.com/{repo}/pull/{number}"
        self.fixture["submissions"].append({
            "id": issue_id, "metadata": {"submission_id": url, "submission_revision": "a" * 40},
        })
        owner, name = repo.split("/")
        self.fixture["intake_links"][issue_id] = [
            {"repo_owner": owner, "repo_name": name, "number": number,
             "state": "draft", "html_url": url},
        ]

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

    def test_only_an_exact_head_submission_linked_to_this_pr_counts(self):
        rows = self.fixture["repos"]["org/a"]
        rows.extend([pr(5, draft=True), pr(6)])
        rows[2]["headRefOid"] = "b" * 40
        self.record_submission("org/b", 6)
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr or result.stdout)
        self.assertEqual([row["pr"] for row in json.loads(result.stdout)["open_waiting"]], [1, 2])
        self.assertTrue(self.promotion.exists())

    def test_submission_read_failure_leaves_work_parked(self):
        self.fixture["submission_read_failure"] = True
        result = self.run_check()
        self.assertEqual(result.returncode, 1, result.stderr or result.stdout)
        self.assertFalse(self.promotion.exists())

    def test_red_submitted_pr_does_not_count(self):
        self.fixture["repos"]["org/a"][2]["statusCheckRollup"][0]["conclusion"] = "FAILURE"
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr or result.stdout)
        self.assertEqual([row["pr"] for row in json.loads(result.stdout)["open_waiting"]], [1, 2])
        self.assertTrue(self.promotion.exists())

    def test_promotion_requires_cap_three_and_verdict_login(self):
        for cap, login in (("4", "reviewer-bot"), ("3", " ")):
            with self.subTest(cap=cap, login=login):
                result = subprocess.run(
                    [sys.executable, str(SCRIPT), "org/a", "--cap", cap,
                     "--reviewer-login", login, "--promote", "TEST-1"],
                    env=self.env, capture_output=True, text=True, check=False,
                )
                self.assertEqual(result.returncode, 2, result.stderr or result.stdout)
                self.assertIn("--promote requires --cap 3 and --reviewer-login", result.stderr)
                self.assertFalse(self.promotion.exists())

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

    def test_unsubmitted_draft_without_checks_does_not_block_promotion(self):
        unfinished = pr(3, draft=True)
        unfinished["statusCheckRollup"] = []
        self.fixture["submissions"].pop(2)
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


    def set_up_submission(self, age_minutes=31):
        worker = "a1000000-0000-4000-8000-000000000001"
        reviewer = "a1000000-0000-4000-8000-000000000002"
        pilot = "a1000000-0000-4000-8000-000000000003"
        issue = "a1000000-0000-4000-8000-000000000004"
        project = "a1000000-0000-4000-8000-000000000005"
        revised = dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=age_minutes)
        self.fixture.update(
            status_locked=True,
            issue={"id": issue, "status": "in_progress", "project_id": project,
                   "updated_at": revised.isoformat(), "assignee_id": worker,
                   "metadata": {"submission_id": "submission-1", "submission_revision": "a" * 40,
                                "worker": worker, "pilot": pilot}},
            linked=[{"repo_owner": "org", "repo_name": "a", "state": "draft", "number": 1,
                     "html_url": "https://github.com/org/a/pull/1"}],
            workflow={"workflow": {"steps": [{"status_key": "agent_review",
                       "handler": {"type": "agent", "id": reviewer}}]}},
        )
        self.fixture["repos"]["org/a"][0].update(
            createdAt=(revised - dt.timedelta(minutes=5)).isoformat(),
            url="https://github.com/org/a/pull/1", isDraft=True,
        )
        self.project, self.reviewer, self.pilot = project, reviewer, pilot
        self.pr = self.fixture["repos"]["org/a"][0]
        self.issue = self.fixture["issue"]

    def run_guard(self, *, apply=True):
        self.fixture_file.write_text(json.dumps(self.fixture))
        args = [sys.executable, str(SCRIPT), "org/a", "--guard-project", self.project,
                "--reviewer-login", "reviewer-bot"]
        if apply:
            args.append("--apply")
        result = subprocess.run(args, cwd=self.workdir, env=self.env,
                                capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 0, result.stderr or result.stdout)
        return json.loads(result.stdout)["submissions"]

    def test_status_locked_submission_requests_exactly_one_review(self):
        self.set_up_submission()
        for _ in range(2):
            self.assertEqual(self.run_guard()[0]["state"], "review_requested")
        posts = json.loads(self.promotion.read_text())
        self.assertEqual(len(posts), 1, posts)
        self.assertIn(f"mention://agent/{self.reviewer}", next(iter(posts.values())))
        self.assertIn("a" * 40, next(iter(posts.values())))

    def test_waits_for_deadline_and_defers_to_active_review(self):
        self.set_up_submission(age_minutes=29)
        self.assertEqual(self.run_guard()[0]["state"], "waiting")
        self.assertFalse(self.promotion.exists())
        self.issue["updated_at"] = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(minutes=30)).isoformat()
        for status in ("queued", "running", "deferred"):
            with self.subTest(status=status):
                self.fixture["runs"] = [{"agent_id": self.reviewer, "status": status}]
                self.assertEqual(self.run_guard()[0]["state"], "review_in_flight")
                self.assertFalse(self.promotion.exists())
        self.fixture["runs"] = []
        self.assertEqual(self.run_guard(apply=False)[0]["state"], "would_request_review")
        self.assertFalse(self.promotion.exists())
        self.issue["updated_at"] = dt.datetime.now(dt.timezone.utc).isoformat()
        self.assertEqual(self.run_guard()[0]["state"], "review_requested")

    def test_stale_verdict_does_not_suppress_recovery_and_exact_verdict_reports_latency(self):
        self.set_up_submission()
        opened = dt.datetime.fromisoformat(self.pr["createdAt"])
        comment = {"author": {"login": "reviewer-bot"},
                   "createdAt": (opened + dt.timedelta(minutes=5)).isoformat(),
                   "body": f"Reviewer (model) reviewed {'b' * 40}: CHANGES NEEDED"}
        self.pr["comments"] = [comment]
        before = self.run_guard(apply=False)[0]
        self.assertEqual(before["state"], "would_request_review")
        self.assertEqual(before["open_to_first_verdict_minutes"], 5)
        self.assertIsNone(before["head_verdict_at"])
        self.pr["comments"].append({
            **comment, "createdAt": (opened + dt.timedelta(minutes=36)).isoformat(),
            "body": f"Reviewer (model) reviewed {'a' * 40}: PASS",
        })
        after = self.run_guard()[0]
        self.assertEqual(after["state"], "verdict")
        self.assertEqual(after["open_to_first_verdict_minutes"], 5)
        self.assertEqual(after["head_verdict_at"], self.pr["comments"][-1]["createdAt"])
        self.assertFalse(self.promotion.exists())
        self.pr["headRefOid"] = "c" * 40
        self.assertEqual(self.run_guard(), [])

    def test_active_alternate_is_checked_by_pilot(self):
        self.set_up_submission()
        self.fixture["runs"] = [{"agent_id": "alternate-reviewer", "status": "running"}]
        self.assertEqual(self.run_guard()[0]["state"], "pilot_alert_posted")
        posts = json.loads(self.promotion.read_text())
        self.assertEqual(len(posts), 1)
        self.assertIn(f"mention://agent/{self.pilot}", next(iter(posts.values())))

    def test_reports_first_verdict_latency_after_request(self):
        self.set_up_submission()
        self.assertIsNone(self.run_guard()[0]["open_to_first_verdict_minutes"])
        opened = dt.datetime.fromisoformat(self.pr["createdAt"])
        self.pr["comments"] = [{
            "author": {"login": "reviewer-bot"},
            "createdAt": (opened + dt.timedelta(minutes=36)).isoformat(),
            "body": f"Reviewer (model) reviewed {'a' * 40}: PASS",
        }]
        self.assertEqual(self.run_guard()[0]["open_to_first_verdict_minutes"], 36)
        self.assertEqual(len(json.loads(self.promotion.read_text())), 1)

    def test_blocked_reviewer_alerts_pilot_once(self):
        self.set_up_submission()
        self.fixture["blocked_agent"] = self.reviewer
        for _ in range(2):
            self.assertEqual(self.run_guard()[0]["state"], "pilot_alert_posted")
        posts = json.loads(self.promotion.read_text())
        self.assertEqual(len(posts), 2, posts)
        self.assertTrue(any(f"mention://agent/{self.pilot}" in post for post in posts.values()))


if __name__ == "__main__":
    unittest.main()
