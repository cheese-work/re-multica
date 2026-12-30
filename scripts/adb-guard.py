#!/usr/bin/python3 -I
"""Linux PATH guard for agent services. Run as the agent, never setuid.

Install as adb in a dedicated administrator-owned directory first on the
service PATH. Keep /etc/multica and its adb.conf administrator-owned and
non-writable by agents. Line one is the absolute real adb path. Remaining
lines are reserved serials, one per line. No environment policy overrides.

Only after owner approval, replace one serial line with:
    SERIAL ISSUE_UUID PID START_TICKS
Use the PID of a dedicated cold provider for that issue and field 22 of its
/proc/PID/stat, never a daemon, shell shared by tasks or warm provider. Remove
the grant at run end and before reboot. Require explicit -s for this exception.

Check command resolution in each service and login shell. A different PATH,
an absolute SDK path or an SDK client talking directly to the server is outside
this guard. Availability means online and unreserved, not lease ownership.
"""
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
from uuid import UUID


POLICY = Path("/etc/multica/adb.conf")
OWNER = 0
# Only commands with a device target. Server management and alternative
# selectors must never get through behind the validated -s.
DEVICE_COMMANDS = frozenset("""
shell exec-in exec-out push pull sync install install-multiple install-multi-package
uninstall logcat bugreport get-state get-serialno get-devpath root unroot remount
reverse forward jdwp track-jdwp tcpip usb disable-verity enable-verity
""".split())


def safe_owner(uid):
    if uid == OWNER:
        return True
    # Some sandboxes map only the agent. All unmapped owners look identical,
    # so the operator must verify root ownership on the host at install.
    ranges = Path("/proc/self/uid_map").read_text().splitlines()
    overflow = int(Path("/proc/sys/kernel/overflowuid").read_text())
    if not ranges or uid != overflow:
        return False
    for row in ranges:
        inside, _, count = map(int, row.split())
        if inside <= 0 or count <= 0 or inside <= uid < inside + count:
            return False
    return True


def read_policy():
    for item, kind in ((POLICY.parent, stat.S_ISDIR), (POLICY, stat.S_ISREG)):
        info = item.lstat()
        if not safe_owner(info.st_uid) or info.st_mode & 0o022 or not kind(info.st_mode):
            raise ValueError("unsafe policy ownership, type or mode")
    binary, *rows = POLICY.read_text().splitlines()
    if not os.path.isabs(binary) or os.path.samefile(binary, __file__) or not rows:
        raise ValueError("expected absolute adb path and reserved serials")
    reserved = {}
    for row in rows:
        serial, *grant = row.split()
        if serial in reserved or not re.fullmatch(r"[A-Za-z0-9_][A-Za-z0-9_.:-]*", serial):
            raise ValueError("invalid reserved serial")
        if grant:
            issue, pid, started = grant
            if str(UUID(issue)) != issue or int(pid) <= 1 or int(started) <= 0:
                raise ValueError("invalid exception")
        reserved[serial] = grant
    return binary, reserved


def approved(grant):
    # An issue ID supplied by the caller alone is never authorization. The
    # operator must also pin a dedicated, non-pooled process for that issue.
    if not grant or "MULTICA_TASK_ENV_FILE" in os.environ:
        return False
    issue, pid, started = grant
    if os.getenv("MULTICA_ISSUE_ID") != issue:
        return False
    parent = os.getppid()
    while parent > 1:
        # comm can contain spaces and parentheses. Fields 4 and 22 follow it.
        fields = Path(f"/proc/{parent}/stat").read_text().rsplit(")", 1)[1].split()
        if str(parent) == pid:
            return fields[19] == started
        parent = int(fields[1])
    return False


def main(args):
    binary, reserved = read_policy()
    if any(k in os.environ for k in ("ADB_SERVER_SOCKET", "ANDROID_ADB_SERVER_ADDRESS",
                                     "ANDROID_ADB_SERVER_PORT")):
        raise ValueError("alternate adb servers are unsupported")
    if args == ["start-server"] and os.getenv("ANDROID_SERIAL") not in reserved:
        os.execv(binary, [binary, *args])
    if args in (["devices"], ["devices", "-l"], ["version"], ["help"]):
        os.execv(binary, [binary, *args])
    listing = subprocess.run([binary, "devices"], capture_output=True, text=True,
                             timeout=10, check=True).stdout.splitlines()
    if not listing or listing[0] != "List of devices attached":
        raise ValueError("unexpected adb inventory")
    devices = {}
    for line in listing[1:]:
        if not line:
            continue
        serial, state = line.split("\t", 1)
        if serial in devices or not re.fullmatch(r"[A-Za-z0-9_][A-Za-z0-9_.:-]*", serial):
            raise ValueError("ambiguous adb inventory")
        devices[serial] = state
    free = [s for s, state in devices.items() if state == "device" and s not in reserved]

    def deny(reason):
        raise SystemExit(f"adb guard: {reason}. Available (check lease): "
                         f"{', '.join(free) or 'none'}. Use adb -s SERIAL COMMAND.")

    target = os.getenv("ANDROID_SERIAL")
    explicit = args[:1] == ["-s"] and len(args) > 1
    if explicit:
        target, args = args[1], args[2:]
    if target is None and len(devices) == 1:
        target = next(iter(devices))
    if target in reserved and not (explicit and approved(reserved[target])):
        deny(f"{target} is reserved")
    # adb accepts another command after wait-for-device. Never forward a tail.
    wait = args == ["wait-for-device"]
    emulator = args[:1] == ["emu"] and re.fullmatch(r"emulator-[0-9]+", target or "")
    if not wait and not emulator and (not args or args[0] not in DEVICE_COMMANDS):
        deny("unsupported command or selector")
    state = devices.get(target)
    if state != "device" and not (wait and state == "offline"):
        deny("select one online device")
    os.environ.pop("ANDROID_SERIAL", None)
    os.execv(binary, [binary, "-s", target, *args])


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        sys.exit(f"adb guard: cannot verify policy or inventory: {exc}")
