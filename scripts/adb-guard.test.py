"""Exercise PATH, policy and exec with a synthetic adb only."""
import os
from pathlib import Path
import runpy
import subprocess
import tempfile
import unittest
from unittest.mock import patch


class GuardTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = root = Path(temp.name)
        self.log = root / "commands"
        self.config = root / "policy"
        self.fake = root / "fake"
        self.fake.write_text("""#!/bin/sh
if [ "$*" = devices ]; then
  printf 'List of devices attached\\n%b\\n' "$DEVICES"
  exit 0
fi
echo "$@" >> commands
exit 23
""")
        self.fake.chmod(0o700)
        self.policy("booked")
        target = root / "adb"
        source = Path(__file__).with_name("adb-guard.py")
        code = source.read_text().replace("/etc/multica/adb.conf", str(self.config))
        code = code.replace("OWNER = 0", f"OWNER = {os.getuid()}")
        target.write_text(code)
        target.chmod(0o700)

    def policy(self, rows):
        self.config.write_text(f"{self.fake}\n{rows}\n")
        self.config.chmod(0o600)

    def adb(self, *args, devices="booked\tdevice\nfree\tdevice", **env):
        return subprocess.run(["adb", *args], cwd=self.root, capture_output=True,
                              text=True, timeout=5,
                              env=dict(PATH=str(self.root), DEVICES=devices, **env))

    def test_reserved(self):
        p = self.adb("-s", "booked", "shell", "id")
        self.assertFalse(self.log.exists(), "reserved command reached adb")
        self.assertNotEqual(p.returncode, 0)
        self.assertIn("reserved", p.stderr)
        self.assertIn("free", p.stderr)


    def test_defaults_and_environment(self):
        for options in (dict(ANDROID_SERIAL="booked"), dict(devices="booked\tdevice")):
            p = self.adb("shell", "id", **options)
            self.assertIn("reserved", p.stderr)
        for options in ({}, dict(ANDROID_SERIAL=""), dict(devices="free\toffline")):
            self.assertNotEqual(self.adb("shell", "id", **options).returncode, 0)
        self.assertFalse(self.log.exists())

    def test_pins_and_preserves_status(self):
        for args, env in [([], dict(devices="free\tdevice")), ([], dict(ANDROID_SERIAL="free")),
                          (["-s", "free"], dict(ANDROID_SERIAL="booked"))]:
            p = self.adb(*args, "shell", "echo hello", **env)
            self.assertEqual(p.returncode, 23, p.stderr)
        self.assertEqual(self.log.read_text(), "-s free shell echo hello\n" * 3)

    def test_rejects_alternate_selectors_and_server_commands(self):
        for args in (["-t", "1", "shell"], ["-sbooked", "shell"], ["-d", "shell"],
                     ["-s", "free", "-s", "booked", "shell"], ["kill-server"],
                     ["reconnect", "offline"], ["-H", "host", "shell"], []):
            self.adb(*args, ANDROID_SERIAL="free")
        self.assertFalse(self.log.exists())

    def test_namespace_owner(self):
        guard = runpy.run_path(str(Path(__file__).with_name("adb-guard.py")))
        for mapping, expected in [("0 0 4294967295", False), ("1002 1002 1", True),
                                  ("1002 1002 1\n0 0 1", False), ("", False),
                                  ("1002 1002 1\n60000 1 1000", False)]:
            with self.subTest(mapping=mapping), patch.object(
                    Path, "read_text", side_effect=[mapping, "60001"]):
                self.assertEqual(guard["safe_owner"](60001), expected)
        with patch.object(Path, "read_text", side_effect=OSError):
            self.assertTrue(guard["safe_owner"](0))

    def test_emulator_workflow(self):
        devices = "booked\tdevice\nemulator-5554\tdevice"
        for args in (["start-server"], ["-s", "emulator-5554", "wait-for-device"],
                     ["-s", "emulator-5554", "emu", "kill"]):
            p = self.adb(*args, devices=devices)
            self.assertEqual(p.returncode, 23, p.stderr)
        self.assertEqual(self.log.read_text(), "start-server\n-s emulator-5554 wait-for-device\n"
                         "-s emulator-5554 emu kill\n")

    def test_wait_while_booting(self):
        p = self.adb("wait-for-device", devices="emulator-5554\toffline")
        self.assertEqual(p.returncode, 23, p.stderr)
        self.assertEqual(self.log.read_text(), "-s emulator-5554 wait-for-device\n")

    def test_emulator_restrictions(self):
        self.policy("emulator-5554")
        devices = "emulator-5554\tdevice\nfree\tdevice"
        for args in (["-s", "emulator-5554", "emu", "kill"], ["wait-for-device"],
                     ["-s", "free", "wait-for-device", "kill-server"],
                     ["-H", "host", "start-server"], ["start-server", "-a"],
                     ["-e", "emu", "kill"], ["connect", "host"], ["start-server"]):
            p = self.adb(*args, devices=devices, ANDROID_SERIAL="emulator-5554")
            self.assertNotEqual(p.returncode, 0)
        self.assertFalse(self.log.exists())

    def test_inventory_is_available(self):
        p = self.adb("devices")
        self.assertEqual(p.returncode, 0)
        self.assertIn("free", p.stdout)
        self.assertFalse(self.log.exists())

    def test_exception_requires_approved_run_and_issue(self):
        issue = "12345678-1234-1234-1234-123456789abc"
        pid = os.getpid()
        start = Path("/proc/self/stat").read_text().rsplit(")", 1)[1].split()[19]
        for process, ticks, current in [(2, start, issue), (pid, "1", issue),
                                        (pid, start, "other")]:
            self.policy(f"booked {issue} {process} {ticks}")
            self.adb("-s", "booked", "shell", MULTICA_ISSUE_ID=current)
        self.policy(f"booked {issue} {pid} {start}")
        self.adb("-s", "booked", "shell", MULTICA_ISSUE_ID=issue, MULTICA_TASK_ENV_FILE="warm")
        self.adb("shell", devices="booked\tdevice", MULTICA_ISSUE_ID=issue)
        self.assertFalse(self.log.exists())
        p = self.adb("-s", "booked", "shell", MULTICA_ISSUE_ID=issue)
        self.assertEqual(p.returncode, 23, p.stderr)
        self.assertEqual(self.log.read_text(), "-s booked shell\n")

    def test_fails_closed(self):
        for listing in ("", "free\tdevice\nfree\tdevice", "bad"):
            self.adb("shell", devices=listing)
        for config in ("", "bad row", "booked\nbooked"):
            self.policy(config)
            self.adb("-s", "free", "shell")
        self.policy("booked")
        self.config.chmod(0o666)
        self.adb("-s", "free", "shell")
        self.config.unlink()
        self.adb("-s", "free", "shell")
        self.assertFalse(self.log.exists())


if __name__ == "__main__":
    unittest.main()
