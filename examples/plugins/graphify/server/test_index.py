import json
import subprocess
import tempfile
import unittest
from pathlib import Path

from index import index_commit, impact


class GraphifyIndexTest(unittest.TestCase):
    def test_exact_commit_and_metadata_only_impact(self):
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory)
            self.git(repo, "init", "-q")
            source = repo / "orders.py"
            source.write_text("def checkout():\n    return 'private body'\n")
            (repo / "alias.py").symlink_to(source.name)
            self.git(repo, "add", ".")
            self.commit(repo, "first")
            first = self.git(repo, "rev-parse", "HEAD")

            source.write_text("def place_order():\n    return 'second private body'\n")
            self.commit(repo, "second")
            second = self.git(repo, "rev-parse", "HEAD")
            source.write_text("def dirty():\n    pass\n")

            mentions = [{"kind": "doc", "id": "doc-1", "path": "orders.py", "symbol": "checkout()"}]
            inputs = [
                dict(mentions[0], body="private Doc body"),
                {"kind": "dm", "id": "dm-1", "path": "orders.py"},
            ]
            before = impact(index_commit(repo / ".git", first), "orders.py", inputs)
            after = impact(index_commit(repo / ".git", second), "orders.py", mentions)
            self.assertEqual(before["mentions"], mentions)
            self.assertEqual(after["dangling_mention"], mentions)
            self.assertFalse(before["cluster_without_knowledge"])
            self.assertTrue(after["cluster_without_knowledge"])
            self.assertEqual(after["sha"], second)
            self.assertNotIn("private body", json.dumps([before, after]))
            self.assertNotIn("dirty", json.dumps(index_commit(repo / ".git", second)))
            with self.assertRaises(KeyError):
                impact(index_commit(repo / ".git", first), "alias.py", mentions)
            with self.assertRaises(ValueError):
                index_commit(repo / ".git", "HEAD")

    def test_missing_partial_clone_blob_cannot_fetch_from_origin(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            repo = root / "origin"
            repo.mkdir()
            self.git(repo, "init", "-q")
            self.git(repo, "config", "uploadpack.allowFilter", "true")
            (repo / "orders.py").write_text("def checkout():\n    return 1\n")
            self.git(repo, "add", ".")
            self.commit(repo, "fixture")
            sha = self.git(repo, "rev-parse", "HEAD")
            subprocess.run(
                ["git", "clone", "-q", "--bare", "--filter=blob:none", repo.as_uri(), root / "cache"],
                check=True,
            )
            for _ in range(2):
                with self.assertRaises(subprocess.CalledProcessError):
                    index_commit(root / "cache", sha)
            # A caller that has separately hydrated the exact commit can retry.
            self.git(root / "cache", "show", f"{sha}:orders.py")
            result = index_commit(root / "cache", sha)
            self.assertIn("orders.py", result["files"])

    @staticmethod
    def git(repo, *args):
        return subprocess.check_output(["git", "-C", repo, *args], text=True).strip()

    def commit(self, repo, message):
        self.git(
            repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
            "commit", "-qam", message,
        )


if __name__ == "__main__":
    unittest.main()
