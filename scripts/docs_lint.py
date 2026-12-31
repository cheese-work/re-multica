"""Read workspace Docs. Exit 0 clean or warnings, 1 BLOCK, 2 unavailable.
Daily Linux job: python3 scripts/docs_lint.py --daily STATE --issue ISSUE
Use a persistent private working directory, dedicated CLI identity and one
state file per workspace/issue. MULTICA_CLI_PATH must point to the approved CLI.
"""
import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path


def bad_title(t):
    if t.startswith("Standing Approvals"):
        return None
    if len(t) > 60:
        return "over 60 characters"
    if re.match(r"\s*(\d+[.)]\s|\[|[A-Z]{2,5}-\d+)", t):
        return "starts with a number, key or bracket"


def repeats_title(t, body):
    m = re.match(r"\s*#\s+(.+)", body)
    return bool(m) and m[1].strip().casefold() == t.strip().casefold()


def run(*args):
    return subprocess.run([os.environ["MULTICA_CLI_PATH"], *args], capture_output=True,
                          text=True, timeout=60)


def cli(*args):
    r = run("doc", *args, "--output", "json")
    if r.returncode:
        raise ValueError("cannot read docs")
    return json.loads(r.stdout)


def scan(read=cli):
    tree = read("list")
    docs = sorted((x for x in tree["docs"] if x["visibility"] == "workspace"
                   and not x.get("project_id")), key=lambda x: x["id"])
    folders = {f["id"]: f for f in tree["folders"]}

    def exempt(x):
        key = x["folder_id"]
        seen = set()
        while key:
            if key in seen:
                raise ValueError("folder cycle")
            seen.add(key)
            folder = folders[key]
            key = folder["parent_id"]
            if not key:
                return re.sub(r"^[67]\.\s*", "", folder["title"]) in (
                    "Hồ sơ và bằng chứng", "Hồ sơ", "Lưu trữ")
        return False

    def fetch(x):
        row = read("get", x["id"])
        if (row["visibility"] != "workspace" or row.get("project_id") or
                any(row[k] != x[k] for k in ("id", "title", "folder_id"))):
            raise ValueError("tree changed")
        return row["content"]

    with ThreadPoolExecutor(3) as pool:
        bodies = dict(zip((x["id"] for x in docs), pool.map(fetch, docs)))
    linked = {i for k, b in bodies.items()
              for i in re.findall(r"(?:mention://doc/|/docs/)([0-9a-f-]{36})", b) if i != k}
    rules = [
        ("BLOCK", "title", lambda x, b: bad_title(x["title"])),
        ("BLOCK", "outside a folder", lambda x, b: not x["folder_id"]),
        ("WARN", "repeats its title", lambda x, b: repeats_title(x["title"], b)),
        ("WARN", "no owner line", lambda x, b: not re.search("phụ trách", b, re.I)),
        ("WARN", "no check date", lambda x, b: not re.search(
            r"(đã (kiểm|đối chiếu)|checked|verified)[^\n]{0,80}\d{1,4}[-/]\d{1,2}", b, re.I)),
        ("WARN", "nothing links to it", lambda x, b: x["id"] not in linked and not exempt(x)),
    ]
    return [(level, name, {x["id"]: x["title"] for x in docs if fails(x, bodies[x["id"]])})
            for level, name, fails in rules]


def report(path, result, post):
    digest = hashlib.sha256(json.dumps(result, sort_keys=True).encode()).hexdigest()
    if path.exists() and path.read_text() == digest:
        return
    summary = "Không đọc đủ dữ liệu." if result is None else "\n".join(
        f"- {level} · {name} · {len(items)}" for level, name, items in result)
    post("Docs lint\n\n" + summary)
    tmp = path.with_suffix(path.suffix + ".new")
    tmp.write_text(digest)
    tmp.replace(path)


def publish(issue, message):
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf8", dir=".") as file:
        file.write(message)
        file.flush()
        if run("issue", "comment", "add", issue, "--content-file", file.name,
               "--output", "table").returncode:
            raise ValueError("post failed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--json", action="store_true")
    parser.add_argument("--daily", type=Path)
    parser.add_argument("--issue")
    args = parser.parse_args()
    if bool(args.daily) != bool(args.issue):
        parser.error("--daily requires --issue and vice versa")
    if args.daily:
        import fcntl
        with open(str(args.daily) + ".lock", "a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            return observe(args)
    return observe(args)


def observe(args):
    try:
        result = scan()
    except (KeyError, ValueError, TypeError, OSError, subprocess.SubprocessError):
        result = None
    if args.daily:
        report(args.daily, result, lambda msg: publish(args.issue, msg))
    if result is None:
        return 2
    if not args.daily:
        rows = [(level, name, [f"{t[:60]} ({bad_title(t)})" if name == "title" else t
                               for t in items.values()]) for level, name, items in result]
        if args.json:
            print(json.dumps(rows, ensure_ascii=False))
        else:
            for level, name, items in rows:
                print(level, name, len(items), items[:4])
    return int(any(level == "BLOCK" and items for level, _, items in result))


if __name__ == "__main__":
    try:
        status = main()
    except (KeyError, ValueError, OSError, subprocess.SubprocessError):
        status = 2
    if status == 2:
        print("Docs lint unavailable", file=sys.stderr)
    sys.exit(status)
