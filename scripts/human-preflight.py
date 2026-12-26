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


def failure_status(code, error=""):
    if code in (128, 255) and re.search(r"Authentication failed|Permission denied \(publickey|could not read Username", error):
        return "missing"
    # Only the CLI's typed authentication/authorization exit is definitive.
    return "missing" if code == 3 else "unknown"


def evaluate(issue, repos, facts=None):
    facts = facts or {}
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
                  "Open blockers: " + ", ".join(x.get("identifier", x.get("id", "unknown")) for x in open_blockers) if open_blockers else "No known open blocker")]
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
        receipt = facts.get(check, {})
        result.append(row(check, receipt.get("status", "unknown"), owner, step, receipt.get("reason", reason)))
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
            return (p.stdout, "present") if p.returncode == 0 else (None, failure_status(p.returncode, p.stderr))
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


def receipt(status, reason):
    return dict(status=status, reason=reason)


def combine(receipts, absent):
    if not receipts:
        return receipt("unknown", absent)
    status = "missing" if any(x["status"] == "missing" for x in receipts) else (
        "present" if all(x["status"] == "present" for x in receipts) else "unknown")
    return receipt(status, "; ".join(x["reason"] for x in receipts))


def lab(model):
    if model and re.search(r"gpt|codex", model, re.I): return "OpenAI"
    if model and "claude" in model.lower(): return "Anthropic"
    if model and "gemini" in model.lower(): return "Google"
    return None


def collect(probes, issue, repos, agents, runtimes):
    text = issue.get("description") or ""
    facts = {}
    gh = os.environ.get("MULTICA_GH_PATH")
    permissions = []
    if gh:
        # Classic scopes are affirmative evidence; App boolean false is not a denial.
        headers, _ = probes.command([gh, "api", "-i", "user"])
        scopes = re.search(r"(?im)^x-oauth-scopes: (.*)$", headers or "")
        if scopes:
            granted = set(x.strip() for x in scopes[1].split(","))
            needs_workflow = "Preflight workflows: yes" in text
            ok = "repo" in granted and (not needs_workflow or "workflow" in granted)
            permissions.append(receipt("present" if ok else "missing", "Classic token scopes checked"))
    facts["github_permissions"] = combine(permissions, "Token scope metadata unavailable; App false permissions are not proof")
    hosts = set(re.findall(r"(?m)^Preflight host: ([A-Za-z0-9_.@-]+)$", text))
    hosts.update(re.findall(r"\bssh +([A-Za-z0-9_][A-Za-z0-9_.@-]*)", text))
    observations = []
    for host in sorted(hosts):
        _, status = probes.command(["ssh", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes",
                                    "-oConnectTimeout=2", "--", host, "true"])
        observations.append(receipt(status, "Noninteractive login: " + host + " (operation rights separate)"))
    secrets = set(re.findall(r"(?m)^Preflight secret: ([A-Z][A-Z0-9_]+)$", text))
    for name in sorted(secrets):
        observations.append(receipt("present" if os.environ.get(name) else "missing", "Local secret presence: " + name))
    facts["hosts_secrets"] = combine(observations, "No explicit host or local secret inventory")
    availability = []
    if isinstance(agents, list) and isinstance(runtimes, list):
        author = next((a for a in agents if a.get("id") == issue.get("assignee_id")), {})
        author_lab = lab(author.get("model"))
        for a in agents:
            if not author_lab or not lab(a.get("model")) or lab(a.get("model")) == author_lab:
                continue
            if a.get("name") not in ("ReviewMan", "Captain Lead"):
                continue
            runtime = next((r for r in runtimes if r.get("id") == a.get("runtime_id")), {})
            if runtime.get("status") == "offline" or runtime.get("paused_at"):
                availability.append(receipt("missing", a["name"] + ": runtime unavailable"))
            elif runtime.get("status") == "online":
                quota = runtime.get("metadata", {}).get("quota_remaining")
                availability.append(receipt("unknown" if not isinstance(quota, (int, float)) else "present" if quota > 0 else "missing",
                                             a["name"] + ": online; quota " + ("unreported" if quota is None else "checked")))
        # One eligible candidate with capacity is sufficient; a busy reviewer is not a human need.
        if any(x["status"] == "present" for x in availability):
            availability = [receipt("present", "Other-lab reviewer runtime with quota available")]
    reviewer = (receipt("unknown", "An eligible reviewer has unreported availability/quota")
                if any(x["status"] == "unknown" for x in availability)
                else combine(availability, "No eligible reviewer runtime receipt"))
    author = next((a for a in (agents or []) if a.get("id") == issue.get("assignee_id")), {}) if isinstance(agents, list) else {}
    runtime = next((r for r in (runtimes or []) if r.get("id") == author.get("runtime_id")), {}) if isinstance(runtimes, list) else {}
    quota = runtime.get("metadata", {}).get("quota_remaining")
    state = ("missing" if runtime.get("status") == "offline" or runtime.get("paused_at") else
             "present" if runtime.get("status") == "online" and isinstance(quota, (int, float)) and quota > 0 else
             "missing" if isinstance(quota, (int, float)) and quota <= 0 else "unknown")
    facts["runtime_reviewer"] = combine([reviewer, receipt(state, "Author runtime and quota: " + state)], "Runtime unavailable")
    # An explicit author declaration describes the current release policy; never infer approval from merge rights.
    declaration = re.findall(r"(?m)^Preflight merge: (approval-required|approved|no-deploy)$", text)
    facts["merge_effect"] = (receipt("missing" if declaration[0] == "approval-required" else "present",
                                    "Author release-policy declaration: " + declaration[0])
                             if len(declaration) == 1 else receipt("unknown", "Release-policy declaration missing or conflicting"))
    return facts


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
        agents_future = pool.submit(probes.read, "agent", "list")
        runtimes_future = pool.submit(probes.read, "runtime", "list")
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
        agents, runtimes = agents_future.result(), runtimes_future.result()
        facts = list(pool.map(lambda i: collect(probes, i, repos, agents, runtimes), issues))
        rows = [x for i, f in zip(issues, facts) for x in evaluate(i, repos, f)]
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
