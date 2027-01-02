"""Build a source-free index for one commit in a daemon-owned Git cache."""

import json
import os
import re
import subprocess
import sys
from contextlib import redirect_stdout
from importlib.metadata import version
from pathlib import Path
from tempfile import TemporaryDirectory

from graphify import build, cluster, extract

GRAPHIFY_VERSION = "0.9.73"
MAX_FILES = 20_000
MAX_SOURCE_BYTES = 64 << 20
MENTION_KINDS = frozenset(("doc", "decision", "project", "issue"))
MENTION_FIELDS = ("kind", "id", "path", "symbol", "key", "status", "linked_pr")


def git(git_dir, *args, input=None):
    # A blobless cache can fetch on cat-file, including on Git versions that
    # do not recognize GIT_NO_LAZY_FETCH. Disable all Git transports here.
    env = {
        "PATH": os.environ.get("PATH", os.defpath),
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_CONFIG_GLOBAL": os.devnull,
        "GIT_ALLOW_PROTOCOL": "",
        "GIT_NO_LAZY_FETCH": "1",
        "GIT_TERMINAL_PROMPT": "0",
    }
    return subprocess.run(
        ["git", "--no-replace-objects", "--git-dir", git_dir, *args],
        input=input, capture_output=True, check=True, timeout=120, env=env,
    ).stdout


def snapshot(git_dir, sha, root):
    entries = git(git_dir, "ls-tree", "-rlz", sha)
    files = []
    size = 0
    for entry in filter(None, entries.split(b"\0")):
        fields, name = entry.split(b"\t", 1)
        mode, kind, oid, length = fields.split()
        if mode not in (b"100644", b"100755") or kind != b"blob":
            continue
        try:
            name = name.decode()
        except UnicodeDecodeError:
            continue
        parts = name.split("/")
        if any(part in ("", ".", "..", ".git") for part in parts) or "\\" in name:
            continue
        path = root / name
        if path.suffix.lower() not in extract._DISPATCH:
            continue
        length = int(length)
        size += length
        files.append((path, oid, length))
        if size > MAX_SOURCE_BYTES or len(files) > MAX_FILES:
            raise ValueError("source index exceeds the pilot size limit")
    if not files:
        return []
    blobs = git(git_dir, "cat-file", "--batch", input=b"".join(oid + b"\n" for _, oid, _ in files))
    offset = 0
    for path, oid, length in files:
        header = oid + b" blob " + str(length).encode() + b"\n"
        start = offset + len(header)
        end = start + length
        if blobs[offset:start] != header or blobs[end:end + 1] != b"\n":
            raise ValueError("incomplete Git snapshot")
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(blobs[start:end])
        offset = end + 1
    return [path for path, _, _ in files]


def index_commit(git_dir, sha):
    if not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", sha):
        raise ValueError("a full commit SHA is required")
    if version("graphifyy") != GRAPHIFY_VERSION:
        raise ValueError(f"graphifyy {GRAPHIFY_VERSION} is required")
    if git(git_dir, "cat-file", "-t", sha).strip() != b"commit":
        raise ValueError("the SHA does not name a commit")
    with TemporaryDirectory(prefix="graphify-") as directory, redirect_stdout(sys.stderr):
        root = Path(directory)
        paths = snapshot(git_dir, sha, root)
        graph = build.build_from_json(
            extract.extract(paths, root=root, cache_root=root, parallel=False), root=root,
        )
        groups = cluster.cluster(graph)
        memberships = {node: group for group, members in groups.items() for node in members}
        files = {path.relative_to(root).as_posix(): {} for path in paths}
        for node, attrs in graph.nodes(data=True):
            path = attrs.get("source_file")
            label = attrs.get("label")
            if path in files and isinstance(label, str) and node in memberships:
                files[path].setdefault(label, []).append(memberships[node])
    return {"sha": sha, "files": files}


def impact(index, file, mentions):
    """Join an index with the caller's already authorized metadata projection."""
    files = index["files"]
    groups = {group for groups in files[file].values() for group in groups}
    related = []
    dangling = []
    anchored = set()
    for supplied in mentions:
        if supplied.get("kind") not in MENTION_KINDS:
            continue
        row = {key: supplied[key] for key in MENTION_FIELDS if isinstance(supplied.get(key), str)}
        if not row.get("id") or not row.get("path"):
            continue
        path = row["path"]
        target = files.get(path)
        symbol = row.get("symbol")
        target_groups = target.get(symbol) if target is not None and symbol else None
        if target is None or (symbol and target_groups is None):
            if path == file:
                dangling.append(row)
            continue
        if target_groups is None:
            target_groups = [group for items in target.values() for group in items]
        anchored.update(target_groups)
        if path == file or groups.intersection(target_groups):
            related.append(row)
    return {
        "sha": index["sha"], "file": file, "mentions": related,
        "dangling_mention": dangling, "cluster_without_knowledge": sorted(groups - anchored),
    }


if __name__ == "__main__":
    json.dump(index_commit(*sys.argv[1:]), sys.stdout, separators=(",", ":"))
