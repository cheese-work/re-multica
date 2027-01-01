import unittest
from pathlib import Path
from subprocess import CalledProcessError

from main_ci_incidents import API, apply, collect, incident_plan

RUN = 53132485299
HEAD = "7c12296f0e6e545a49265d4ce47d2320ddd11c27"
FRONTEND = "lint:packages/views/common/config-approval-card.tsx:no-restricted-syntax"
BACKEND = "go:channel/engine:TestRouter_HeldRunTellsTheSenderWhereToVerify"


def fixture_jobs(attempt=1):
    # Reconstructed from the issue record. Numeric job and step IDs are synthetic.
    rows = [
        ("frontend-build", ["Build, type check, and lint"]),
        ("backend-tests", ["Test"]),
        ("frontend", ["Summary"]),
        ("backend", ["Summary"]),
    ]
    return [
        {"id": i, "run_id": RUN, "run_attempt": attempt, "name": name,
         "html_url": f"https://example.test/job/{i}", "conclusion": "failure", "runner_name": "x99",
         "steps": [{"number": n, "name": step, "conclusion": "failure"} for n, step in enumerate(steps, 1)]}
        for i, (name, steps) in enumerate(rows, 1)
    ]


def fixture_report(jobs, attempt=1, head=HEAD):
    def github(path):
        prefix = f"{API}/runs/{RUN}/attempts/{attempt}"
        if path == prefix:
            return {"id": RUN, "run_attempt": attempt, "head_sha": HEAD, "head_branch": "main",
                    "status": "completed", "path": ".github/workflows/ci.yml",
                    "event": "schedule", "conclusion": "failure", "updated_at": "2027-01-01T11:40:54Z"}
        if path.startswith(prefix + "/jobs?"):
            page = int(path.rsplit("=", 1)[1])
            return {"total_count": len(jobs), "jobs": jobs[page - 1:page]}
        if path.startswith(f"{API}/workflows/ci.yml/runs?"):
            return {"workflow_runs": []}
        raise AssertionError(path)

    return collect(github, RUN, attempt, head)


def product(job, fingerprint, issue=None):
    return {"job": job, "kind": "product",
            "causes": [{"fingerprint": fingerprint, "issue": issue, "evidence": "fixture diagnostics"}]}


class FakeMultica:
    def __init__(self, existing=False):
        self.issues = {
            key: {"identifier": key, "status_category": "in_progress", "assignee_id": owner,
                  "title": key, "description": ""}
            for key, owner in [("RC-1522", "owner-1"), ("RC-1542", "owner-2")]
        } if existing else {}
        self.comments = {}
        self.fail = ""
        self.lose_create_response = False

    def __call__(self, *args):
        def option(flag):
            return args[args.index(flag) + 1]

        if args[:2] == ("issue", "search"):
            return {"issues": [row for row in self.issues.values() if args[2] in row["title"]]}
        if args[:2] == ("issue", "get"):
            return self.issues[args[2]]
        if args[:3] == ("issue", "comment", "add"):
            key = (args[3], option("--idempotency-key"))
            self.comments.setdefault(key, Path(option("--content-file")).read_text())
            return {}
        if args[:2] == ("issue", "create"):
            title = option("--title")
            if self.fail and self.fail in title:
                raise CalledProcessError(1, args)
            key = f"RC-{len(self.issues) + 1}"
            issue = {"identifier": key, "title": title, "status_category": "todo",
                     "assignee_id": option("--assignee-id"),
                     "description": Path(option("--description-file")).read_text()}
            self.issues[key] = issue
            if self.lose_create_response:
                raise CalledProcessError(1, args)
            return issue
        raise AssertionError(args)


class MainCI(unittest.TestCase):
    def test_recorded_replay_reuses_both_issues_and_lists_summaries(self):
        report = fixture_report(fixture_jobs())
        self.assertEqual([j["name"] for j in report["jobs"]],
                         ["frontend-build", "backend-tests", "frontend", "backend"])
        triage = [product(1, FRONTEND, "RC-1522"), product(2, BACKEND, "RC-1542"),
                  {"job": 3, "kind": "aggregate"}, {"job": 4, "kind": "aggregate"}]
        cli = FakeMultica(existing=True)
        for _ in range(2):
            result = apply(report, triage, cli)
        self.assertEqual([(row["result"]["issue"], row["result"]["owner"]) for row in result["incidents"]],
                         [("RC-1522", "owner-1"), ("RC-1542", "owner-2")])
        self.assertEqual(len(cli.comments), 2)
        self.assertEqual(len(cli.issues), 2)

    def test_real_cause_names_keep_identity_across_attempts(self):
        names = [
            "lint:packages/views/card.tsx:@typescript-eslint/no-explicit-any",
            "lint:app/[workspaceSlug]/(dashboard)/page.tsx:no-restricted-syntax",
            "vitest:card.test.tsx:renders the card",
        ]
        for name in names:
            with self.subTest(name=name):
                cli = FakeMultica()
                triage = [product(1, name), product(2, BACKEND)]
                first = apply(fixture_report(fixture_jobs()[:2]), triage, cli)
                self.assertEqual([row["result"]["action"] for row in first["incidents"]], ["created", "created"])
                retry = apply(fixture_report(fixture_jobs(2)[:2], 2), triage, cli)
                self.assertEqual([row["result"]["action"] for row in retry["incidents"]], ["updated", "updated"])
                self.assertEqual(len(cli.issues), 2)

    def test_malformed_cause_leaves_valid_sibling_eligible(self):
        cli = FakeMultica()
        triage = [product(1, "invalid\nline"), product(2, BACKEND)]
        result = apply(fixture_report(fixture_jobs()[:2]), triage, cli)
        self.assertTrue(result["unresolved_jobs"])
        self.assertEqual([row["cause"] for row in result["incidents"]], [BACKEND])
        self.assertEqual(len(cli.issues), 1)

    def test_aggregate_only_is_unresolved(self):
        cli = FakeMultica()
        result = apply(fixture_report(fixture_jobs()[2:]), [
            {"job": 3, "kind": "aggregate"}, {"job": 4, "kind": "aggregate"},
        ], cli)
        self.assertEqual(result["unresolved_jobs"], [3, 4])
        self.assertFalse(cli.issues)

    def test_single_job_reports_all_failed_steps(self):
        jobs = fixture_jobs()[:1]
        jobs[0]["steps"].append({"number": 2, "name": "Verify", "conclusion": "failure"})
        report = fixture_report(jobs)
        self.assertEqual([step["name"] for step in report["jobs"][0]["steps"]],
                         ["Build, type check, and lint", "Verify"])
        cli = FakeMultica()
        result = apply(report, [product(1, FRONTEND)], cli)
        self.assertEqual(result["incidents"][0]["result"]["action"], "created")
        self.assertEqual(len(cli.issues), 1)

    def test_partial_write_and_later_attempt(self):
        cli = FakeMultica()
        cli.fail = FRONTEND
        triage = [product(1, FRONTEND), product(2, BACKEND)]
        report = fixture_report(fixture_jobs()[:2])
        result = apply(report, triage, cli)
        self.assertIn("error", result["incidents"][0])
        self.assertEqual(len(cli.issues), 1)
        cli.fail = ""
        apply(report, triage, cli)
        apply(fixture_report(fixture_jobs(2)[:2], 2), triage, cli)
        self.assertEqual(len(cli.issues), 2)
        self.assertEqual(len(cli.comments), 2)

    def test_create_committed_before_response_failed(self):
        cli = FakeMultica()
        cli.lose_create_response = True
        result = apply(fixture_report(fixture_jobs()[:1]), [product(1, FRONTEND)], cli)
        self.assertEqual(result["incidents"][0]["result"]["action"], "already recorded")
        self.assertEqual(len(cli.issues), 1)

    def test_infrastructure_and_aggregate_only(self):
        jobs = fixture_jobs()[1::2]
        jobs[0].update(steps=[], runner_name=None)
        cli = FakeMultica()
        result = apply(fixture_report(jobs), [
            {"job": 2, "kind": "infrastructure"}, {"job": 4, "kind": "aggregate"},
        ], cli)
        self.assertEqual(result["incidents"], [])
        self.assertEqual(cli.issues, {})

    def test_bad_attempt_or_incomplete_triage_fails_before_writes(self):
        with self.assertRaises(ValueError):
            fixture_report(fixture_jobs(2))
        with self.assertRaises(ValueError):
            fixture_report(fixture_jobs(), head="0" * 40)
        with self.assertRaises(ValueError):
            incident_plan(fixture_report(fixture_jobs()), [product(1, FRONTEND)])


if __name__ == "__main__":
    unittest.main()
