"""Replay actual vault sync entry points against synthetic project Docs.

Usage: python3 e2e/kg-vault-project-scope.py /path/to/authorized/kg-vault
The checkout is supplied explicitly; this test never fetches private code or credentials.
"""
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(sys.argv.pop(1)).resolve()))
from kg_vault.sources import multica
from kg_vault import multica_plugin as plugin


class ProjectDocsStayOutOfVault(unittest.TestCase):
    def replay(self, source, initial, detail=None, final=None, have=None):
        doc = dict(id="scope-doc", title="Synthetic", visibility=initial,
                   project_id="private-project", revision=1, updated_at="same-time",
                   workspace_id="ws", content="project canary")
        puts, removes = [], []
        class Transport:
            workspace, slug, origin = "ws", "synthetic", "https://example.test"
            scans = 0
            def listed(self):
                self.scans += 1
                return dict(doc, visibility=final if self.scans > 1 and final else initial)
            def call(self, method, **args):
                if method == "list_issues": return dict(issues=[], total=0)
                if method == "list_docs":
                    assert args["scope"] == "workspace"
                    return dict(docs=[self.listed()], total_docs=1)
                if method == "get_doc": return dict(doc, visibility=detail or initial)
                raise AssertionError(method)
            def rows(self, kind):
                return plugin.Rows({doc["id"]: self.listed()} if kind == "docs" else {})
            def get(self, path): return dict(doc, visibility=detail or initial)
        transport = Transport()
        if source == "member":
            multica.sync(dict(client=transport, workspace="ws", ok=lambda x:x,
                              put=lambda *row:puts.append(row), remove=removes.append,
                              commit=lambda:None), have or {}, lambda x:x)
        else:
            with patch.object(plugin, "Client", return_value=transport):
                plugin.sync("https://example.test", "ws", have or {},
                            lambda *row:puts.append(row), removes.append, lambda x:x)
        return puts, removes

    def test_project_scope_never_indexes(self):
        for source in ("member", "plugin"):
            with self.subTest(source=source):
                puts, removes = self.replay(source, "project")
                self.assertEqual(puts, [])
                self.assertIn("multica:doc:scope-doc", removes)

    def test_existing_copy_removed_without_timestamp_change(self):
        for source in ("member", "plugin"):
            with self.subTest(source=source):
                puts, removes = self.replay(source, "project", have={"multica:doc:scope-doc":"same-time"})
                self.assertEqual(puts, [])
                self.assertIn("multica:doc:scope-doc", removes)

    def test_narrowing_during_read_or_final_scan(self):
        for source in ("member", "plugin"):
            for stage in ("detail", "final"):
                with self.subTest(source=source, stage=stage):
                    puts, removes = self.replay(source, "workspace", **{stage:"project"})
                    self.assertEqual(puts, [])
                    self.assertIn("multica:doc:scope-doc", removes)

    def test_workspace_regression(self):
        for source in ("member", "plugin"):
            with self.subTest(source=source):
                puts, removes = self.replay(source, "workspace")
                self.assertEqual(len(puts), 1)
                self.assertEqual(removes, [])

if __name__ == "__main__":
    unittest.main()
