import unittest
from unittest.mock import Mock, patch
from pathlib import Path
from tempfile import TemporaryDirectory
import docs_lint as lint


class TestDocs(unittest.TestCase):
    def test_rules(self):
        for t in ("1. README", "2) Test", "[BLIND] x", "RC-444 · ROI", "ế"*61):
            self.assertTrue(lint.bad_title(t))
        for t in ("Prod-1 · Nhập thiết kế vào Cooper", "GitHub App Tevo · Thứ tự làm (RC-444)",
                  "Standing Approvals"+"x"*61, "ế"*60):
            self.assertFalse(lint.bad_title(t))

    def test_scope(self):
        a, b = "a"*36, "b"*36
        docs = [dict(id=a, title="[A]", folder_id=None, visibility="workspace"),
                dict(id=b, title="B", folder_id="child", visibility="workspace"),
                dict(visibility="private"), dict(visibility="project", project_id="p")]
        folders = [dict(id="child", parent_id="root"), dict(id="root", parent_id=None)]
        def read(cmd, key=None):
            if cmd == "list":
                return dict(docs=docs, folders=folders)
            return dict(title="[A]" if key==a else "B", folder_id=None if key==a else "child", id=key, visibility="workspace", content={
                a: "# [a]\nmention://doc/"+a,
                b: "Phụ trách · Đã kiểm 2026-12-30"}[key])
        for name in ("6. Hồ sơ và bằng chứng", "Hồ sơ và bằng chứng", "Lưu trữ", "7. Lưu trữ"):
            folders[1]["title"] = name
            result = lint.scan(read)
            self.assertEqual([list(v) for _, _, v in result], [[a]]*6)
            docs.reverse()
            self.assertEqual(result, lint.scan(read))
        folders[1]["title"] = "Other"
        self.assertEqual(len(lint.scan(read)[-1][2]), 2)
        for prefix in ("mention://doc/", "/docs/"):
            def linked(cmd, key=None):
                row = read(cmd, key)
                if key == b:
                    row["content"] += " "+prefix+a
                return row
            self.assertEqual(list(lint.scan(linked)[-1][2]), [b])
        with self.assertRaises(ValueError):
            lint.scan(lambda cmd,*args: read(cmd) if cmd=="list" else dict(visibility="private"))

    def test_changes(self):
        with TemporaryDirectory() as root:
            path = Path(root)/"state"
            post = Mock()
            bad = [("BLOCK","title",{"id":"secret"})]
            good = [("BLOCK","title",{})]
            for result in (bad,bad,None,None,bad,good,good):
                lint.report(path,result,post)
            self.assertEqual(post.call_count,4)
            self.assertNotIn("secret",str(post.call_args_list)+path.read_text())
            post.side_effect = OSError()
            old = path.read_text()
            with self.assertRaises(OSError):
                lint.report(path,bad,post)
            self.assertEqual(old,path.read_text())

    @patch("docs_lint.subprocess.run")
    def test_error(self, run):
        run.return_value.returncode = 1
        run.return_value.stderr = "secret"
        with self.assertRaisesRegex(ValueError, "^cannot read docs$"):
            lint.cli("list")

    @patch("docs_lint.publish")
    @patch("docs_lint.scan")
    def test_daily(self, scan, publish):
        with TemporaryDirectory() as root:
            state = str(Path(root)/"state")
            args = ["docs_lint.py", "--daily", state, "--issue", "TEST-1"]
            scan.side_effect = [ValueError(), ValueError(), [("WARN", "owner", {"a":"A"})],
                                [("BLOCK", "title", {"a":"X", "b":"Y"})],
                                [("BLOCK", "title", {"b":"Y", "a":"X"})],
                                [("BLOCK", "title", {"b":"Y", "c":"X"})]]
            with patch("sys.argv", args):
                self.assertEqual([lint.main() for _ in range(6)], [2,2,0,1,1,1])
            self.assertEqual(publish.call_count, 4)
