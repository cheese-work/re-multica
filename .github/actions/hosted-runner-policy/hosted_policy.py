"""Require a reason and the exact selector for each hosted runner exception."""
import argparse
import json
from pathlib import Path
import sys

import yaml


def hosted(selector):
    if isinstance(selector, dict):
        selector = selector.get("labels")
    labels = [selector] if isinstance(selector, str) else selector
    return not isinstance(labels, list) or "self-hosted" not in labels


def selectors(root):
    for path in sorted((root / ".github/workflows").iterdir()):
        if path.suffix not in {".yml", ".yaml"}:
            continue
        if path.is_symlink():
            raise ValueError(f"workflow is a symlink: {path.name}")
        workflow = yaml.load(path.read_text(), Loader=yaml.BaseLoader)
        for job_id, job in workflow["jobs"].items():
            if "runs-on" in job and hosted(job["runs-on"]):
                yield f"{path.name}:{job_id}", job["runs-on"]


def violations(root, allowed):
    unexpected = []
    for key, selector in selectors(root):
        entry = allowed.get(key, {})
        reason = entry.get("reason")
        if entry.get("runs-on") != selector or not isinstance(reason, str) or not reason.strip():
            unexpected.append(key)
    return unexpected


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path)
    parser.add_argument("allowlist", type=argparse.FileType(), help="JSON from the trusted base ref")
    args = parser.parse_args()
    for key in (unexpected := violations(args.root, json.load(args.allowlist))):
        print(f"Workflow job {key!r}: hosted or unresolved runs-on requires a matching exception with a reason", file=sys.stderr)
    return int(bool(unexpected))


if __name__ == "__main__":
    sys.exit(main())
