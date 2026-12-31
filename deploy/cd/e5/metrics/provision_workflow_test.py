"""Replay the actual provisioning workflow guard without GitHub or E5."""
import os
from pathlib import Path
import subprocess
import unittest

import yaml


class ProvisionWorkflowTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        root = Path(__file__).resolve().parents[4]
        cls.workflow = yaml.load(
            (root / ".github/workflows/e5-posthog-provision.yml").read_text(),
            Loader=yaml.BaseLoader,
        )
        cls.job = cls.workflow["jobs"]["provision"]

    def guard(self, **overrides):
        env = {
            "PATH": os.environ["PATH"],
            "GITHUB_REF": "refs/heads/main",
            "GITHUB_SHA": "a" * 40,
            "GITHUB_ACTOR": "owner",
            "GITHUB_TRIGGERING_ACTOR": "owner",
            "DEPLOY_OWNERS": "other, owner",
        }
        return subprocess.run(
            ["bash", "-c", self.job["steps"][0]["run"]],
            env=env | overrides, capture_output=True, text=True,
        )

    def test_owner_defaults(self):
        self.assertEqual(self.workflow["on"], {"workflow_dispatch": ""})
        self.assertEqual(self.job["steps"][1]["with"]["ref"], "${{ github.sha }}")
        self.assertEqual(self.job["steps"][2]["env"]["REGION"], "us")
        self.assertEqual(self.guard().returncode, 0)

    def test_dispatch_by_bot_is_rejected_even_when_owner_reruns(self):
        run = self.guard(GITHUB_ACTOR="re-cheese-dev[bot]")
        self.assertNotEqual(run.returncode, 0)
        self.assertIn("allowed E5 owners", run.stderr)

    def test_non_owner_cannot_rerun_owner_dispatch(self):
        run = self.guard(GITHUB_TRIGGERING_ACTOR="other-user")
        self.assertNotEqual(run.returncode, 0)
        self.assertIn("allowed E5 owners", run.stderr)

    def test_another_ref_is_rejected(self):
        run = self.guard(GITHUB_REF="refs/heads/test")
        self.assertNotEqual(run.returncode, 0)
        self.assertIn("main and its dispatch SHA", run.stderr)


if __name__ == "__main__":
    unittest.main(verbosity=2)
