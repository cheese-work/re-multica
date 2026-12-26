#!/usr/bin/env python3
"""Read-only human preflight. No model, writes, dispatch, or authorization probes.

Usage: python3 scripts/human-preflight.py RC-123
Run on the machine that will perform the work, using MULTICA_CLI_PATH.
Unknown means unproved, not permission to proceed or a request to a human.
"""
import concurrent.futures
import json
import os
import re
import subprocess
import sys
import time


def failure_status(code):
    # Only the CLI's typed authentication/authorization exit is definitive.
    return "missing" if code == 3 else "unknown"


def evaluate(issue, repos):
    identity = issue.get("identifier", issue.get("id", "unknown"))
    def row(check, status, owner, step, reason):
        return dict(check=check, status=status, owner=owner,
                    waiting_step=step, reason=reason, issues=[identity])
    blockers = issue.get("blocked_by", [])
    open_blockers = [x for x in blockers if x.get("closed") is False]
    known_blockers = all(isinstance(x.get("closed"), bool) for x in blockers)
    result = [row("blockers", "missing" if open_blockers else
                  "present" if known_blockers else "unknown",
                  "blocker owner", "dependent work",
                  "Open blocker" if open_blockers else "No known open blocker")]
    result.append(row("repository", "unknown" if repos is None else
                      "present" if repos else "missing", "project owner",
                      "repository work", "Attached repositories checked separately" if repos
                      else "Repository attachment unavailable" if repos is None else "No attached repository"))
    for check, owner, step, reason in [
        ("github_permissions", "repository admin", "push / PR / workflow edits",
         "Read access cannot prove push, PR creation or workflow permission"),
        ("hosts_secrets", "host / secret owner", "host operation / credential use",
         "No structured inventory or operation-scoped permission receipt"),
        ("runtime_reviewer", "runtime owner / review coordinator", "execution / review",
         "Quota and eligible reviewer availability not proved"),
        ("merge_effect", "release owner", "deploy / restart",
         "Merge effects and current approval requirements not proved"),
    ]:
        result.append(row(check, "unknown", owner, step, reason))
    lines = re.findall(r"^Human needed: (none|device|sign-in|product choice|design)\s*$",
                       issue.get("description") or "", re.M)
    status = "unknown" if len(lines) > 1 else "present" if lines == ["none"] else "missing"
    result.append(row("human_declaration", status, "issue author", "declare human dependency",
                      "Missing Human needed line" if not lines else
                      "Conflicting declarations" if len(lines) > 1 else "Human needed: " + lines[0]))
    return result


class Probes:
    def __init__(self, seconds=9):
        self.deadline = time.monotonic() + seconds
        self.cli = os.environ.get("MULTICA_CLI_PATH")

    def command(self, args):
        remaining = self.deadline - time.monotonic()
        if remaining <= 0:
            return None, "unknown"
        try:
            p = subprocess.run(args, capture_output=True, text=True,
                               timeout=min(remaining, 2), start_new_session=True,
                               env={**os.environ, "GIT_TERMINAL_PROMPT": "0",
                                    "MULTICA_HTTP_TIMEOUT": "2s"})
            return (p.stdout, "present") if p.returncode == 0 else (None, failure_status(p.returncode))
        except (OSError, subprocess.TimeoutExpired):
            return None, "unknown"

    def read(self, *args):
        if not self.cli:
            return None
        data, _ = self.command([self.cli, *args, "--output", "json"])
        try:
            return json.loads(data) if data is not None else None
        except (TypeError, ValueError):
            return None


def report(issue_id):
    probes = Probes()
    requested = probes.read("issue", "get", issue_id, "--compact")
    if not isinstance(requested, dict):
        return dict(issue=issue_id, report_only=True, status="unknown", reason="Issue read unavailable")
    root = requested
    if requested.get("parent_issue_id"):
        root = probes.read("issue", "get", requested["parent_issue_id"], "--compact")
        if not isinstance(root, dict):
            return dict(issue=issue_id, report_only=True, status="unknown", reason="Parent read unavailable")
    # The pool bounds ALL v2 reads to at most three simultaneous requests.
    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
        children_future = pool.submit(probes.read, "issue", "children", root["id"])
        resources_future = pool.submit(probes.read, "project", "resource", "list", root.get("project_id", ""))
        children, resources = children_future.result(), resources_future.result()
        if isinstance(children, dict) and isinstance(children.get("stages"), list):
            children = ([x for stage in children["stages"] for x in stage.get("issues", [])]
                        + children.get("unstaged", []))
        repos = [x.get("resource_ref", {}).get("url") for x in resources
                 if x.get("resource_type") == "github_repo"] if isinstance(resources, list) else None
        # CLI children are grouped by stage. Do not mistake an unfamiliar shape for no children.
        coverage = "root only; child inventory not interpreted"
        issues = [root]
        if isinstance(children, list) and not children:
            coverage = "whole parent (no children)"
        elif isinstance(children, list) and all(isinstance(x, dict) and "id" in x for x in children):
            details = list(pool.map(lambda x: probes.read("issue", "get", x["id"], "--compact"), children))
            issues.extend(x for x in details if isinstance(x, dict))
            coverage = "whole parent" if all(isinstance(x, dict) for x in details) else "partial child reads"
        rows = [x for issue in issues for x in evaluate(issue, repos)]
        for url, (_, state) in zip(repos or [], pool.map(
                lambda url: probes.command(["git", "-c", "core.sshCommand=ssh -oBatchMode=yes -oConnectTimeout=2", "ls-remote", "--", url]) if isinstance(url, str) and re.fullmatch(r"https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", url) else (None, "unknown"), repos or [])):
            rows.append(dict(check="repository_read", status=state, owner="repository admin",
                             waiting_step="repository work", reason="git ls-remote receipt: " + str(url),
                             issues=[x.get("identifier", x["id"]) for x in issues]))
    bundled = {}
    for row in rows:
        key = (row["check"], row["status"], row["reason"])
        if key in bundled:
            bundled[key]["issues"] = sorted(set(bundled[key]["issues"] + row["issues"]))
        else:
            bundled[key] = row
    return dict(issue=root.get("identifier", root["id"]), report_only=True,
                coverage=coverage, observations=list(bundled.values()),
                elapsed_seconds=round(9 - max(0, probes.deadline-time.monotonic()), 3))


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("Usage: human-preflight.py <issue>")
    print(json.dumps(report(sys.argv[1]), indent=2))
