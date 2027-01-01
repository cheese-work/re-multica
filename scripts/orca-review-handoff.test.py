"""Offline replay of the #742 dependency and fresh admission checks."""

import datetime as dt
import json
from pathlib import Path
import subprocess
import sys
import unittest

SCRIPT = Path(__file__).with_name("orca-review-handoff.py")
REPO = "cheese-work/re-multica"
HEAD = "846406b44ec71ebe9fb08c652d30d26eccca00b8"
KEY = f"{REPO} 742 {HEAD}"


def at(time):
    return dt.datetime.fromisoformat(f"2027-01-01T{time}+07:00").timestamp()


def replay():
    # 13:56:03 green and 17:43:03 Orca claim are from the #742 export.
    # Simulate the V2 scheduler being offline and no eligible review progressing.
    return {
        "now": at("14:26:03"),
        "pr": {
            "repo": REPO, "number": 742, "head": HEAD, "state": "OPEN",
            "mergeable": "MERGEABLE", "labels": ["codex-review"],
            "files": ["server/internal/handler/pr_review_claim.go"],
        },
        "ci": {"head": HEAD, "state": "green", "green_since": at("13:56:03")},
        "review": {"head": HEAD, "state": "idle", "idle_since": at("13:56:03"),
                   "route": "unknown"},
        "claims": {},
        "handoffs": {},
    }


class OrcaHandoffTest(unittest.TestCase):
    def run_check(self, data, candidate=None, expected_exit=0):
        args = [sys.executable, "-B", str(SCRIPT)]
        if candidate is not None:
            args.extend(["--candidate", candidate])
        # No GitHub, Multica or Orca credentials, CLI, or running scheduler.
        result = subprocess.run(args, input=json.dumps(data), capture_output=True,
                                text=True, env={}, check=False)
        self.assertEqual(result.returncode, expected_exit, result.stderr)
        return result.stdout.strip(), json.loads(result.stderr)

    def test_offline_742_wait_and_admit(self):
        data = replay()
        data["now"] -= 1
        self.assertEqual(self.run_check(data)[0], "")
        data["now"] += 1
        candidate, log = self.run_check(data)
        self.assertEqual(candidate, f"{KEY} review_stalled")
        self.assertEqual(log["eligible_since"], at("13:56:03"))
        self.assertEqual(self.run_check(data, candidate)[0], candidate)

    def test_positive_unavailability_only(self):
        data = replay()
        data["now"] = at("14:00:00")
        self.assertEqual(self.run_check(data)[0], "")
        data["review"]["route"] = "unavailable"
        self.assertEqual(self.run_check(data)[0], f"{KEY} route_unavailable")
        data["review"]["state"] = "unknown"
        self.assertEqual(self.run_check(data)[0], "")

    def test_dispatch_and_gate_path_scope(self):
        cases = [
            ("server/internal/handler/pr_review_claim.go", "review_stalled"),
            ("server/internal/handler/pr_review_checks.go", "review_stalled"),
            ("server/internal/handler/pr_ci_handoff.go", "review_stalled"),
            ("server/internal/service/runtime_fallback.go", "review_stalled"),
            (".github/workflows/no-hold.yml", "review_stalled"),
            ("server/internal/service/runtime_watchdog.go", "out_of_scope"),
        ]
        for path, expected_reason in cases:
            with self.subTest(path=path):
                data = replay()
                data["pr"]["files"] = [path]
                output, log = self.run_check(data)
                self.assertEqual(log["reason"], expected_reason)
                expected_output = f"{KEY} review_stalled" if expected_reason == "review_stalled" else ""
                self.assertEqual(output, expected_output)

    def test_admission_rechecks_fresh_gates(self):
        candidate = self.run_check(replay())[0]
        cases = [
            ("pr", "head", "b" * 40, "candidate_changed"),
            ("pr", "labels", ["hold"], "pr_ineligible"),
            ("pr", "state", "CLOSED", "pr_ineligible"),
            ("pr", "mergeable", "CONFLICTING", "pr_ineligible"),
            ("pr", "mergeable", "UNKNOWN", "pr_ineligible"),
            ("pr", "files", ["server/internal/service/runtime_watchdog.go"], "out_of_scope"),
            ("ci", "state", "red", "required_ci_unverified"),
            ("ci", "state", "unknown", "required_ci_unverified"),
            ("ci", "head", "b" * 40, "required_ci_unverified"),
            ("review", "state", "progressing", "review_ineligible"),
            ("review", "state", "verdict", "review_ineligible"),
            ("review", "state", "unknown", "review_ineligible"),
            ("review", "head", "b" * 40, "review_ineligible"),
            ("review", "idle_since", at("14:24:00"), "waiting"),
        ]
        for section, field, value, reason in cases:
            with self.subTest(section=section, field=field, value=value):
                data = replay()
                data[section][field] = value
                output, log = self.run_check(data, candidate)
                self.assertEqual(output, "")
                self.assertEqual(log["reason"], reason)

    def test_742_orca_claim_and_verdict(self):
        data = replay()
        candidate = self.run_check(data)[0]
        data["now"] = at("17:43:04")
        data["claims"][KEY] = at("17:43:03")
        output, log = self.run_check(data, candidate)
        self.assertEqual(output, "")
        self.assertEqual(log["reason"], "already_claimed")
        self.assertTrue(log["claimed"])
        self.assertEqual(log["claim_at"], at("17:43:03"))

        data["now"] = at("17:49:11")
        data["claims"].clear()
        data["review"]["state"] = "verdict"
        self.assertEqual(self.run_check(data, candidate)[1]["reason"], "review_ineligible")

    def test_durable_receipt_suppresses_retry_after_claim_expiry(self):
        data = replay()
        candidate = self.run_check(data)[0]
        data["now"] = at("21:00:00")
        data["claims"][KEY] = at("17:43:03")
        data["handoffs"][KEY] = at("17:42:30")
        output, log = self.run_check(data, candidate)
        self.assertEqual(output, "")
        self.assertFalse(log["claimed"])
        self.assertEqual(log["reason"], "already_handed_off")
        self.assertEqual(log["handoff_at"], at("17:42:30"))

    def test_different_heads_have_distinct_claims_and_receipts(self):
        data = replay()
        data["now"] = at("17:43:04")
        data["claims"][KEY] = data["handoffs"][KEY] = at("17:43:03")
        head = "b" * 40
        for section in ("pr", "ci", "review"):
            data[section]["head"] = head
        self.assertEqual(self.run_check(data)[0], f"{REPO} 742 {head} review_stalled")

    def test_missing_or_malformed_evidence_fails_closed(self):
        data = replay()
        candidate = self.run_check(data)[0]
        del data["claims"]
        self.assertEqual(self.run_check(data, candidate, expected_exit=2)[0], "")
        data["claims"] = {KEY: data["now"] + 1}
        self.assertEqual(self.run_check(data, candidate, expected_exit=2)[0], "")


if __name__ == "__main__":
    unittest.main()
