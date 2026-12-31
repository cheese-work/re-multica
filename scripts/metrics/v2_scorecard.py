#!/usr/bin/env python3
"""RC-146 V2 priced scorecard: USD/merged PR, USD/closed issue, issues/PR, cache hit, waste, WEI.

Two phases, zero LLM cost:
  collect  -> live, read-only: paged `multica` CLI reads + `gh api` merge verification.
              Writes a scrubbed snapshot JSON (ids, timestamps, statuses, token counts only;
              no comment bodies, run outputs, emails or titles).
  report   -> offline, deterministic: snapshot + pinned pricing JSON -> Markdown / digest / checkpoint.
              Same inputs give byte-identical output (offline replay).

Pricing never falls back to a sibling model. A usage row is priced only when its exact model id
(after the documented prefix rule) exists in the pinned table AND every token class with a
non-zero count has a rate. Anything else is reported as unpriced, never as $0.
"""
from __future__ import annotations

import argparse
import concurrent.futures as cf
import datetime as dt
import hashlib
import json
import os
import re
import statistics
import subprocess
import sys
from collections import defaultdict

SCHEMA = "rc146-snapshot/1"
ICT = dt.timezone(dt.timedelta(hours=7))
TOKEN_CLASSES = (
    ("input_tokens", "input_cost_per_token"),
    ("output_tokens", "output_cost_per_token"),
    ("cache_read_tokens", "cache_read_input_token_cost"),
    ("cache_write_tokens", "cache_creation_input_token_cost"),
)
FAILED = {"failed"}
WASTED = {"failed", "cancelled"}
TERMINAL = {"completed", "failed", "cancelled"}
DONE_STATUSES = {"done"}
REVIEW_STATUSES = {"agent_review", "in_review"}
REWORK_STATUSES = {"in_progress", "todo", "backlog"}  # review sent work back; `blocked` is a wait, not rework
# Name patterns and baseline cohorts are deployment data: they stay outside the repository.
UNSET_PATTERN = r"(?!)"  # matches nothing
PRODUCT_PATTERN = os.environ.get("RC146_PRODUCT_PATTERN") or UNSET_PATTERN
CATEGORIES = ("Product", "Meta", "Unknown")
PR_URL = re.compile(r"github\.com/([\w.-]+)/([\w.-]+)/pull/(\d+)")


def load_baseline(path):
    """{"prs": {"owner/repo#n": [issues, merged_at, sha8, runs, io, cache_read, cache_write]}, "status": {}}"""
    if not path:
        return {}, {}
    with open(path) as f:
        data = json.load(f)
    return data["prs"], data["status"]


BASELINE, BASELINE_STATUS = load_baseline(os.environ.get("RC146_BASELINE"))


# ----------------------------------------------------------------------------- utils

def parse_ts(s):
    if not s:
        return None
    s = s.replace("Z", "+00:00")
    if "." in s:
        head, rest = s.split(".", 1)
        m = re.match(r"(\d+)(.*)", rest)
        frac, tz = m.group(1)[:6], m.group(2)
        s = f"{head}.{frac}{tz}"
    return dt.datetime.fromisoformat(s).astimezone(dt.timezone.utc)


def iso(t):
    return t.astimezone(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ") if t else None


def ict(t):
    return t.astimezone(ICT).strftime("%Y-%m-%d %H:%M ICT") if t else "n/a"


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


def quantile(sorted_vals, q):
    """Linear interpolation between closest ranks (numpy default / Hyndman-Fan type 7)."""
    n = len(sorted_vals)
    if n == 0:
        return None
    if n == 1:
        return sorted_vals[0]
    pos = (n - 1) * q
    lo = int(pos)
    hi = min(lo + 1, n - 1)
    return sorted_vals[lo] + (sorted_vals[hi] - sorted_vals[lo]) * (pos - lo)


def gini(vals):
    """Gini of non-negative values; 0 = perfectly equal, ->1 = one item holds everything."""
    v = sorted(vals)
    n = len(v)
    s = sum(v)
    if n == 0 or s == 0:
        return None
    cum = sum((i + 1) * x for i, x in enumerate(v))
    return (2 * cum) / (n * s) - (n + 1) / n


def dist(vals):
    v = sorted(vals)
    if not v:
        return None
    p50 = quantile(v, 0.5)
    p95 = quantile(v, 0.95)
    top = sorted(v, reverse=True)[:5]
    return {
        "n": len(v), "mean": sum(v) / len(v), "p50": p50, "p90": quantile(v, 0.9), "p95": p95,
        "p99": quantile(v, 0.99), "max": v[-1], "p95_p50": (p95 / p50) if p50 else None,
        "top5_avg": sum(top) / len(top), "gini": gini(v),
    }


# ----------------------------------------------------------------------------- pricing

class Pricing:
    def __init__(self, table, provenance):
        self.table = table
        self.provenance = provenance

    @classmethod
    def load(cls, path, meta_path=None):
        with open(path, "rb") as f:
            raw = f.read()
        table = json.loads(raw)
        prov = {"path": os.path.basename(path), "sha256": hashlib.sha256(raw).hexdigest(), "entries": len(table)}
        if meta_path and os.path.exists(meta_path):
            with open(meta_path) as f:
                prov.update(json.load(f))
        return cls(table, prov)

    @staticmethod
    def candidates(model):
        """Exact id first; then strip routing prefixes only (`custom:<route>:`, `<provider>/`).
        Never strips version/tier suffixes and never maps to a sibling model."""
        out = [model]
        m = re.match(r"^custom:[^:]+:(.+)$", model)
        if m:
            out.append(m.group(1))
        if "/" in out[-1]:
            out.append(out[-1].split("/", 1)[1])
        return out

    def resolve(self, model):
        for i, c in enumerate(self.candidates(model or "")):
            if c in self.table and isinstance(self.table[c], dict):
                return c, ("exact" if i == 0 else "prefix-stripped")
        return None, "missing-model"

    def cache_usd(self, row):
        """(cache_read USD, cache_write USD) for a fully priced row, else None."""
        usd, status, key = self.price_row(row)
        if status != "priced":
            return None
        rates = self.table[key]
        return (int(row.get("cache_read_tokens") or 0) * float(rates.get("cache_read_input_token_cost") or 0),
                int(row.get("cache_write_tokens") or 0) * float(rates.get("cache_creation_input_token_cost") or 0))

    def price_row(self, row):
        """Return (usd or None, status, key). status in priced|missing-model|missing-rate:<class>."""
        key, how = self.resolve(row.get("model"))
        if key is None:
            return None, "missing-model", None
        rates = self.table[key]
        usd = 0.0
        for tok, rate_key in TOKEN_CLASSES:
            n = int(row.get(tok) or 0)
            if n == 0:
                continue
            rate = rates.get(rate_key)
            if rate is None:
                return None, f"missing-rate:{tok}", key
            usd += n * float(rate)
        return usd, "priced", key


# ----------------------------------------------------------------------------- collect (live, read-only)

class Live:
    def __init__(self, cli, gh, workers):
        self.cli, self.gh, self.workers = cli, gh, workers
        self.calls = 0

    def run(self, argv, allow_fail=False):
        self.calls += 1
        p = subprocess.run(argv, capture_output=True, text=True)
        if p.returncode != 0:
            if allow_fail:
                return None, p.stderr
            raise RuntimeError(f"{argv[1:4]} failed rc={p.returncode}: {p.stderr.strip()[:300]}")
        return p.stdout, p.stderr

    def mj(self, *args, allow_fail=False):
        out, err = self.run([self.cli, *args, "--output", "json"], allow_fail=allow_fail)
        return (json.loads(out) if out else None), err


def scrub_usage(rows):
    keep = ("model", "provider", "input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens")
    return [{k: r.get(k) for k in keep} for r in (rows or [])]


def scrub_run(r, source):
    return {
        "id": r["id"], "agent_id": r.get("agent_id"), "issue_id": r.get("issue_id"),
        "chat_session_id": r.get("chat_session_id"), "autopilot_run_id": r.get("autopilot_run_id"),
        "kind": r.get("kind"), "status": r.get("status"), "attempt": r.get("attempt"),
        "created_at": r.get("created_at"), "started_at": r.get("started_at"),
        "completed_at": r.get("completed_at"), "usage": scrub_usage(r.get("usage")), "sources": [source],
    }


def classify_maker(body, head_ref, run_tails):
    """V1, V2, Orca or unknown, from the PR body's attribution line, then the run record. Never guessed."""
    body = body or ""
    if re.search(r"\bAgent: [^\n]*?Requested by: [^\n]*?Issue: RC-\d+", body):
        return "v2"
    if re.search(r"(?i)\bTool:[^\n]*\bOrca\b|\bOrca (?:chat|workspace|worktree)(?: name)?\s*[:\"`]"
                 r"|\b(?:Claude Code|Codex) in Orca\b|\bOrca tasks? task_", body):
        return "orca"
    if re.search(r"Issue: CHE-\d+", body):
        return "v1"
    m = re.match(r"agent/[^/]+/([0-9a-f]{12})$", head_ref or "")
    return "v2" if m and m.group(1) in run_tails else "unknown"


def revert_targets(repo, body):
    return [f"{r or repo}#{n}" for r, n in re.findall(r"(?m)^Reverts ([\w.-]+/[\w.-]+)?#(\d+)", body or "")]


def collect(args):
    live = Live(args.cli, args.gh, args.workers)
    captured = dt.datetime.now(dt.timezone.utc)
    warnings = []
    agents, _ = live.mj("agent", "list")
    agents = [{"id": a["id"], "name": a["name"], "model": a.get("model"), "runtime_id": a.get("runtime_id"),
               "thinking_level": a.get("thinking_level")} for a in agents]
    projects = {}
    for extra in ([], ["--archived"]):
        page, _ = live.mj("project", "list", *extra)
        for pr in (page if isinstance(page, list) else (page or {}).get("projects", [])):
            projects[pr["id"]] = {"id": pr["id"], "title": pr.get("title"), "archived": bool(pr.get("archived_at"))}

    # Issues, paged.
    issues, offset = [], 0
    while True:
        page, _ = live.mj("issue", "list", "--include-closed", "--limit", "100", "--offset", str(offset),
                          "--fields", "id,identifier,status,status_category,parent_issue_id,project_id,created_at,metadata,assignee_type,due_date")
        batch = page.get("issues", []) if isinstance(page, dict) else page
        for i in batch:
            # Keep only the PR URL from metadata.submission_pr; every other metadata value is free text.
            sp = (i.pop("metadata", None) or {}).get("submission_pr")
            m = PR_URL.search(sp) if isinstance(sp, str) else None
            i["submission_pr"] = f"{m.group(1)}/{m.group(2)}#{m.group(3)}" if m else None
        issues.extend(batch)
        if not (isinstance(page, dict) and page.get("has_more")) or not batch:
            break
        offset += len(batch)
    issue_ids = {i["id"] for i in issues}
    if len(issue_ids) != len(issues):
        warnings.append(f"issue list returned {len(issues) - len(issue_ids)} duplicate ids across pages (deduped)")

    runs = {}

    def add_run(r, source):
        cur = runs.get(r["id"])
        if cur is None:
            runs[r["id"]] = scrub_run(r, source)
        elif source not in cur["sources"]:
            cur["sources"].append(source)

    # Source A: every agent's run history, cursor-paged.
    for a in agents:
        before = None
        while True:
            argv = ["agent", "tasks", a["id"], "--limit", "200"] + (["--before", before] if before else [])
            page, err = live.mj(*argv)
            for r in page or []:
                add_run(r, "agent_tasks")
            m = re.search(r'--before "([^"]+)"', err or "")
            if not m or not page:
                break
            before = m.group(1)

    # Source B: per-issue run history + PR links + timeline + server usage (false-zero proof).
    def per_issue(iss):
        iid = iss["id"]
        r_runs, _ = live.mj("issue", "runs", iid)
        prs, _ = live.mj("issue", "pull-requests", iid)
        tl, _ = live.mj("issue", "timeline", iid)
        usage, _ = live.mj("issue", "usage", iid, allow_fail=True)
        return iid, r_runs or [], (prs or {}).get("pull_requests", []), tl or [], usage

    issue_extra = {}
    with cf.ThreadPoolExecutor(max_workers=args.workers) as ex:
        for iid, r_runs, prs, tl, usage in ex.map(per_issue, issues):
            for r in r_runs:
                add_run(r, "issue_runs")
            status_changes = [
                {"at": e["created_at"], "from": (e.get("details") or {}).get("from"),
                 "to": (e.get("details") or {}).get("to"), "actor_type": e.get("actor_type")}
                for e in tl if e.get("type") == "activity" and e.get("action") == "status_changed"]
            member_touches = sorted(e["created_at"] for e in tl if e.get("actor_type") == "member")
            issue_extra[iid] = {
                "status_changes": sorted(status_changes, key=lambda x: x["at"]),
                "deadline_slips": [
                    {"at": e["created_at"], "seconds": (e.get("details") or {}).get("slip_seconds")}
                    for e in tl if e.get("type") == "activity" and e.get("action") == "deadline_slipped"
                ],
                "member_touches": member_touches,
                "prs": [{"key": f'{p["repo_owner"]}/{p["repo_name"]}#{p["number"]}', "state": p.get("state"),
                         "merged_at": p.get("merged_at"), "author": p.get("author_login"),
                         "link_source": p.get("link_source")} for p in prs],
                "server_usage": ({k: usage.get(k) for k in ("cost_usd_ticks", "task_count", "terminal_task_count",
                                  "metered_task_count", "unreported_task_count", "total_input_tokens",
                                  "total_output_tokens", "total_cache_read_tokens", "total_cache_write_tokens")}
                                 if isinstance(usage, dict) else None),
            }

    # GitHub verification of every linked PR (snapshot state can be stale, e.g. merged after the snapshot).
    pr_keys = sorted({p["key"] for x in issue_extra.values() for p in x["prs"]} | {i["submission_pr"] for i in issues if i.get("submission_pr")})

    run_tails = {r.replace("-", "")[-12:] for r in runs}

    def gh_pr(key):
        owner_repo, num = key.split("#")
        out, err = live.run([args.gh, "api", f"repos/{owner_repo}/pulls/{num}"], allow_fail=True)
        if out is None:
            return key, {"error": ((err or "").strip().splitlines() or ["unknown"])[-1][:120]}
        d = json.loads(out)
        return key, {"state": d.get("state"), "merged_at": d.get("merged_at"), "closed_at": d.get("closed_at"),
                     "created_at": d.get("created_at"), "merge_commit_sha": d.get("merge_commit_sha") if d.get("merged_at") else None,
                     "author": (d.get("user") or {}).get("login"), "head_sha": (d.get("head") or {}).get("sha"),
                     "base_ref": (d.get("base") or {}).get("ref"),
                     "maker": classify_maker(d.get("body"), (d.get("head") or {}).get("ref"), run_tails),
                     "reverts": revert_targets(owner_repo, d.get("body")),
                     "default_branch": ((d.get("base") or {}).get("repo") or {}).get("default_branch")}

    gh = {}
    with cf.ThreadPoolExecutor(max_workers=args.workers) as ex:
        for key, d in ex.map(gh_pr, pr_keys):
            gh[key] = d

    snap = {
        "schema": SCHEMA, "captured_at": iso(captured),
        "source": {"cli_calls": live.calls, "cli_version": live.run([args.cli, "--version"])[0].splitlines()[0]},
        "agents": sorted(agents, key=lambda a: a["id"]),
        "projects": sorted(projects.values(), key=lambda x: x["id"]),
        "issues": sorted([{**i, **issue_extra.get(i["id"], {})} for i in issues], key=lambda i: i["id"]),
        "runs": sorted(runs.values(), key=lambda r: r["id"]),
        "github_prs": dict(sorted(gh.items())),
        "warnings": warnings,
    }
    with open(args.out, "w") as f:
        json.dump(snap, f, indent=1, sort_keys=True)
        f.write("\n")
    print(f"snapshot {args.out} sha256={sha256_file(args.out)} issues={len(issues)} runs={len(runs)} "
          f"prs={len(gh)} cli_calls={live.calls}", file=sys.stderr)


# ----------------------------------------------------------------------------- model (offline)

class Model:
    def __init__(self, snap, pricing, asof=None, product_pattern=None):
        self.product_pattern = product_pattern
        if snap.get("schema") != SCHEMA:
            raise ValueError(f"unsupported snapshot schema {snap.get('schema')!r}")
        self.snap, self.pricing = snap, pricing
        self.asof = parse_ts(asof) if asof else parse_ts(snap["captured_at"])
        self.agents = {a["id"]: a for a in snap["agents"]}
        self.issues = {i["id"]: i for i in snap["issues"]}
        self.by_ident = {i["identifier"]: i for i in snap["issues"]}
        self.projects = {x["id"]: x for x in snap.get("projects", [])}
        self.product_re = re.compile(getattr(self, "product_pattern", None) or PRODUCT_PATTERN, re.I)
        # Dedup runs by id (snapshot already keyed, but guard against hand-built / merged inputs).
        seen, self.runs, self.dup_runs = set(), [], 0
        for r in snap["runs"]:
            if r["id"] in seen:
                self.dup_runs += 1
                continue
            seen.add(r["id"])
            self.runs.append(self._price_run(r))
        self._build_prs()
        self._build_issue_close()

    # -- runs
    def _price_run(self, r):
        r = dict(r)
        rows = r.get("usage") or []
        r["tok"] = {k: sum(int(x.get(k) or 0) for x in rows) for k, _ in TOKEN_CLASSES}
        r["io"] = r["tok"]["input_tokens"] + r["tok"]["output_tokens"]
        r["metered"] = bool(rows)
        priced_usd, unpriced = 0.0, []
        for x in rows:
            usd, status, _ = self.pricing.price_row(x)
            if status == "priced":
                priced_usd += usd
            else:
                unpriced.append((x.get("model") or "<none>", status, x))
        r["usd"] = priced_usd
        r["unpriced"] = unpriced
        r["pricing"] = ("unmetered" if not rows else "priced" if not unpriced
                        else "unpriced" if len(unpriced) == len(rows) else "partial")
        r["t"] = parse_ts(r.get("completed_at")) or parse_ts(r.get("created_at"))
        r["terminal"] = r.get("status") in TERMINAL
        return r

    # -- PRs
    def _build_prs(self):
        prs = {}
        self.pr_mismatch = []
        for iss in self.snap["issues"]:
            for p in iss.get("prs", []):
                d = prs.setdefault(p["key"], {"key": p["key"], "issue_ids": set(), "snapshot": p, "via": set()})
                d["issue_ids"].add(iss["id"])
                d["via"].add("pr_link")
        for iss in self.snap["issues"]:
            key = iss.get("submission_pr")
            if key:
                d = prs.setdefault(key, {"key": key, "issue_ids": set(), "snapshot": {"state": None, "merged_at": None}, "via": set()})
                d["issue_ids"].add(iss["id"])
                d["via"].add("metadata.submission_pr")
        self.parent_excluded = []
        for key, d in prs.items():
            # No shared parent: drop an umbrella issue when one of its children is linked to the same PR.
            parents = {self.issues[i].get("parent_issue_id") for i in d["issue_ids"] if i in self.issues}
            drop = {i for i in d["issue_ids"] if i in parents}
            for i in sorted(drop):
                self.parent_excluded.append((key, self.issues[i]["identifier"]))
            d["issue_ids"] -= drop
        for key, d in prs.items():
            g = self.snap.get("github_prs", {}).get(key) or {}
            d["gh"] = g
            d["merged_at"] = parse_ts(g.get("merged_at"))
            d["verified"] = "error" not in g and bool(g)
            snap_m = parse_ts(d["snapshot"].get("merged_at"))
            if d["verified"] and "pr_link" in d["via"] and (snap_m != d["merged_at"]):
                self.pr_mismatch.append((key, d["snapshot"].get("state"), iso(snap_m), iso(d["merged_at"])))
            if not d["verified"]:
                d["merged_at"] = snap_m  # fallback, flagged in report
            d["merge_source"] = None if not d["merged_at"] else ("github" if d["verified"] else "multica-fallback")
            base, default = g.get("base_ref"), g.get("default_branch")
            d["delivery"] = ("unknown" if not (d["verified"] and base and default)
                             else "default" if base == default else "non-default")
            d["base_ref"] = base
            d["agent_pr"] = (g.get("author") or d["snapshot"].get("author") or "").endswith("[bot]")
            d["issue_ids"] = sorted(d["issue_ids"])
            ids = set(d["issue_ids"])
            d["runs"] = sorted((r for r in self.runs if r.get("issue_id") in ids and d["merged_at"]
                                and r["terminal"] and parse_ts(r.get("completed_at"))
                                and parse_ts(r["completed_at"]) <= d["merged_at"]), key=lambda r: r["id"])
        self.prs = prs

    def _build_issue_close(self):
        for iss in self.issues.values():
            done_at = None
            for sc in iss.get("status_changes", []):
                if sc.get("to") in DONE_STATUSES:
                    done_at = parse_ts(sc["at"])
                elif sc.get("from") in DONE_STATUSES and sc.get("to") not in DONE_STATUSES:
                    done_at = None  # reopened
            iss["done_at"] = done_at if iss.get("status") in DONE_STATUSES else None
            if iss.get("status") in DONE_STATUSES and done_at is None:
                iss["done_at_missing"] = True

    # -- windows
    def window(self, days_back_end, length=7):
        end = self.asof - dt.timedelta(days=days_back_end)
        return end - dt.timedelta(days=length), end

    def metrics(self, start, end, cfg):
        inw = lambda t: t is not None and start <= t < end
        runs = [r for r in self.runs if r["terminal"] and inw(r["t"])]
        inflight = [r for r in self.runs if not r["terminal"] and inw(parse_ts(r.get("created_at")))]
        merged_all = sorted([p for p in self.prs.values() if inw(p["merged_at"])], key=lambda p: p["key"])
        # Delivery = GitHub-confirmed merge into the repo default branch. Every per-PR metric uses deliveries.
        merged = [p for p in merged_all if p["merge_source"] == "github" and p["delivery"] == "default"]
        closed = sorted([i for i in self.issues.values() if inw(i.get("done_at"))], key=lambda i: i["identifier"])
        usd = sum(r["usd"] for r in runs)
        cov = coverage(runs)
        m = {"start": start, "end": end, "runs": len(runs), "inflight": len(inflight), "usd": usd, "coverage": cov,
             "merged": merged, "merged_all": merged_all, "closed": closed}
        m["status"] = {s: sum(1 for r in runs if r["status"] == s) for s in sorted(TERMINAL)}
        m["unmetered_runs"] = sum(1 for r in runs if not r["metered"])
        m["fail_rate"] = (m["status"]["failed"] / len(runs)) if runs else None
        m["wasted_usd"] = sum(r["usd"] for r in runs if r["status"] in WASTED)
        m["non_issue_usd"] = sum(r["usd"] for r in runs if not r.get("issue_id"))
        m["tok"] = {k: sum(r["tok"][k] for r in runs) for k, _ in TOKEN_CLASSES}
        n_pr, n_iss = len(merged), len(closed)
        m["merged_gh"] = [p for p in merged_all if p["merge_source"] == "github"]
        m["merged_fallback"] = [p for p in merged_all if p["merge_source"] == "multica-fallback"]
        m["merged_nondefault"] = [p for p in m["merged_gh"] if p["delivery"] == "non-default"]
        m["merged_gh_unknown_base"] = [p for p in m["merged_gh"] if p["delivery"] == "unknown"]
        m["excluded"] = [p for p in merged_all if p not in merged]
        m["excluded_cost"] = [(p["key"], sum(r["usd"] for r in p["runs"]), coverage(p["runs"])) for p in m["excluded"]]
        # Overlap: one run can be attributed to several merged PRs (issue linked to more than one PR).
        owners = defaultdict(list)
        for p in merged:
            for r in p["runs"]:
                owners[r["id"]].append(p["key"])
        pairs = defaultdict(lambda: [0, 0.0])
        for rid, keys in owners.items():
            if len(keys) > 1:
                rr = next(r for p in merged for r in p["runs"] if r["id"] == rid)
                for i, a in enumerate(sorted(keys)):
                    for b in sorted(keys)[i + 1:]:
                        pairs[(a, b)][0] += 1
                        pairs[(a, b)][1] += rr["usd"]
        m["overlap"] = sorted(((a, b, n, u) for (a, b), (n, u) in pairs.items()), key=lambda x: (-x[2], x[0], x[1]))
        m["shared_runs"] = {k: sum(1 for keys in owners.values() if k in keys and len(keys) > 1) for k in (p["key"] for p in merged)}
        m["attributed_sum_usd"] = sum(r["usd"] for p in merged for r in p["runs"])
        m["attributed_unique_usd"] = sum({r["id"]: r["usd"] for p in merged for r in p["runs"]}.values())
        # Cache: hit rate paired with read / write / matched USD over fully priced rows; all-row hit shown too.
        pr_tok = {"input_tokens": 0, "cache_read_tokens": 0, "cache_write_tokens": 0}
        all_tok = {"input_tokens": 0, "cache_read_tokens": 0, "cache_write_tokens": 0}
        m["cache_read_usd"] = m["cache_write_usd"] = 0.0
        for r in runs:
            for x in r.get("usage") or []:
                for k in all_tok:
                    all_tok[k] += int(x.get(k) or 0)
                cu = self.pricing.cache_usd(x)
                if cu is not None:
                    for k in pr_tok:
                        pr_tok[k] += int(x.get(k) or 0)
                    m["cache_read_usd"] += cu[0]
                    m["cache_write_usd"] += cu[1]
        m["cache_hit_priced"] = cache_hit(pr_tok)
        m["cache_hit_all"] = cache_hit(all_tok)
        m["cache_matched_usd"] = m["cache_read_usd"] + m["cache_write_usd"]
        # Product / Meta / Unknown by measured agent seconds (each run counted, concurrency not merged) and deliveries.
        secs = {c: 0.0 for c in CATEGORIES}
        untimed = 0
        for r in runs:
            st, en = parse_ts(r.get("started_at")), parse_ts(r.get("completed_at"))
            if st and en and en >= st:
                secs[self.issue_category(r.get("issue_id"))] += (en - st).total_seconds()
            else:
                untimed += 1
        tot_s = sum(secs.values())
        m["category_seconds"] = secs
        m["category_share"] = {c: (secs[c] / tot_s if tot_s else None) for c in CATEGORIES}
        m["untimed_runs"] = untimed
        m["category_deliveries"] = {c: sum(1 for p in merged if self.pr_category(p) == c) for c in CATEGORIES}
        m["product_delivery_share"] = (m["category_deliveries"]["Product"] / len(merged)) if merged else None
        m["usd_per_pr"] = usd / n_pr if n_pr else None
        m["usd_per_issue"] = usd / n_iss if n_iss else None
        m["runs_per_pr"] = len(runs) / n_pr if n_pr else None
        m["io_per_pr"] = (m["tok"]["input_tokens"] + m["tok"]["output_tokens"]) / n_pr if n_pr else None
        m["cr_per_pr"] = m["tok"]["cache_read_tokens"] / n_pr if n_pr else None
        linked_closed = {iid for p in merged for iid in p["issue_ids"] if self.issues.get(iid, {}).get("status") in DONE_STATUSES}
        linked_any = {iid for p in merged for iid in p["issue_ids"]}
        m["issues_per_pr"] = len(linked_any) / n_pr if n_pr else None
        m["closed_issues_per_pr"] = len(linked_closed) / n_pr if n_pr else None
        pr_per_issue = [sum(1 for p in merged if i["id"] in p["issue_ids"]) for i in closed]
        m["prs_per_closed_issue"] = sum(pr_per_issue) / n_iss if n_iss else None
        # per-PR attributed cost (runs on linked issues completed <= merge, deduped by run id)
        m["pr_cost"] = [(p["key"], sum(r["usd"] for r in p["runs"]), coverage(p["runs"])) for p in merged]
        # per-issue lifetime cost for issues closed in window
        by_issue = defaultdict(list)
        for r in self.runs:
            if r.get("issue_id") and r["terminal"]:
                by_issue[r["issue_id"]].append(r)
        m["issue_cost"] = [(i["identifier"], sum(r["usd"] for r in by_issue[i["id"]]), len(by_issue[i["id"]]),
                            coverage(by_issue[i["id"]])) for i in closed]
        ic = [c for _, c, _, _ in m["issue_cost"]]
        m["issue_ge10"] = sum(1 for c in ic if c >= 10) / n_iss if n_iss else None
        m["issue_ge20"] = sum(1 for c in ic if c >= 20) / n_iss if n_iss else None
        m["issue_ge20runs"] = sum(1 for _, _, n, _ in m["issue_cost"] if n >= 20) / n_iss if n_iss else None
        # human touches and first pass, per merged PR
        touches, first_pass = [], []
        for p in merged:
            t = 0
            rework = False
            for iid in p["issue_ids"]:
                iss = self.issues.get(iid, {})
                t += sum(1 for x in iss.get("member_touches", []) if parse_ts(x) <= p["merged_at"])
                for sc in iss.get("status_changes", []):
                    if parse_ts(sc["at"]) <= p["merged_at"] and sc.get("from") in REVIEW_STATUSES and sc.get("to") in REWORK_STATUSES:
                        rework = True
            touches.append(t)
            first_pass.append(not rework)
        m["human_touches_per_pr"] = sum(touches) / n_pr if n_pr else None
        m["first_pass_rate"] = sum(first_pass) / n_pr if n_pr else None
        # cache cohorts (model, agent)
        coh = defaultdict(lambda: {"input_tokens": 0, "output_tokens": 0, "cache_read_tokens": 0, "cache_write_tokens": 0})
        for r in runs:
            for x in r.get("usage") or []:
                c = coh[(x.get("model") or "<none>", r.get("agent_id"))]
                for k, _ in TOKEN_CLASSES:
                    c[k] += int(x.get(k) or 0)
        m["cache"] = []
        for (model, agent), c in sorted(coh.items()):
            total = sum(c.values())
            hit = cache_hit(c)
            cu = self.pricing.cache_usd({"model": model, **c})
            m["cache"].append({"model": model, "agent": self.agent_name(agent), "total": total, "hit": hit,
                               "cache_usd": cu,
                               "eligible": total >= cfg.cache_min_tokens,
                               "flag": total >= cfg.cache_min_tokens and hit is not None and hit < cfg.cache_hit_floor})
        # agent token share (all token classes)
        share = defaultdict(int)
        for r in runs:
            share[r.get("agent_id")] += sum(r["tok"].values())
        tot = sum(share.values())
        m["agent_share"] = sorted(((self.agent_name(a), v / tot) for a, v in share.items()), key=lambda x: -x[1]) if tot else []
        m["wei"] = wei(m, cfg, (end - start).total_seconds() / 86400)
        return m

    def issue_category(self, iid):
        """Product if the issue's project title matches the configured product pattern, Meta for any other known
        project, Unknown for chat/non-issue runs, missing projects or projects absent from the snapshot."""
        iss = self.issues.get(iid) if iid else None
        if not iss or not iss.get("project_id"):
            return "Unknown"
        proj = self.projects.get(iss["project_id"])
        if not proj or not proj.get("title"):
            return "Unknown"
        return "Product" if self.product_re.search(proj["title"]) else "Meta"

    def pr_category(self, p):
        cats = {self.issue_category(i) for i in p["issue_ids"]}
        return "Product" if "Product" in cats else "Meta" if "Meta" in cats else "Unknown"

    def agent_name(self, aid):
        a = self.agents.get(aid)
        return a["name"] if a else (aid or "<none>")[:8]


def cache_hit(t):
    """Single formula for every output: cache_read / (input + cache_read + cache_write)."""
    denom = int(t.get("input_tokens") or 0) + int(t.get("cache_read_tokens") or 0) + int(t.get("cache_write_tokens") or 0)
    return int(t.get("cache_read_tokens") or 0) / denom if denom else None


def cache_cells(cu):
    """Read | write | matched USD cells for a cohort; UNPRICED when its rows have no price."""
    if cu is None:
        return "UNPRICED | UNPRICED | UNPRICED"
    return f"{usd(cu[0])} | {usd(cu[1])} | {usd(cu[0] + cu[1])}"


def usd_cov(x, cov):
    """Matched USD with its coverage made explicit: UNPRICED, a lower bound, or exact."""
    if x is None:
        return "n/a"
    tc = cov.get("token_coverage") if isinstance(cov, dict) else cov
    if tc is None:
        return usd(x)
    if tc == 0:
        return "UNPRICED"
    if tc < 1:
        return "≥ " + usd(x)
    return usd(x)


def coverage(runs):
    c = {"runs": len(runs), "priced": 0, "partial": 0, "unpriced": 0, "unmetered": 0,
         "priced_tokens": 0, "unpriced_tokens": 0, "missing": defaultdict(int)}
    for r in runs:
        c[r["pricing"]] += 1
        for x in r.get("usage") or []:
            n = sum(int(x.get(k) or 0) for k, _ in TOKEN_CLASSES)
            if any(u[2] is x for u in r["unpriced"]):
                c["unpriced_tokens"] += n
            else:
                c["priced_tokens"] += n
        for model, status, x in r["unpriced"]:
            c["missing"][f"{model} ({status})"] += sum(int(x.get(k) or 0) for k, _ in TOKEN_CLASSES)
    tot = c["priced_tokens"] + c["unpriced_tokens"]
    c["token_coverage"] = c["priced_tokens"] / tot if tot else None
    c["missing"] = dict(sorted(c["missing"].items()))
    return c


def _logscore(actual, target):
    """100 at <= target, 0 at >= 10x target, linear in log10 between."""
    import math
    if actual is None or target <= 0:
        return None
    if actual <= target:
        return 100.0
    return max(0.0, 100.0 * (1 - math.log10(actual / target)))


def wei(m, cfg, days):
    """WEI 0-100 = 0.4 Cost + 0.3 Throughput + 0.2 Reliability + 0.1 Balance. Any missing part -> WEI n/a."""
    n_pr = len(m["merged"])
    cov = m["coverage"]["token_coverage"]
    parts = {}
    parts["cost"] = _logscore(m["usd_per_pr"], cfg.wei_usd_per_pr_target) if n_pr and cov and cov >= cfg.wei_min_coverage else None
    parts["throughput"] = min(100.0, 100.0 * (n_pr / days) / cfg.wei_prs_per_day_target) if days > 0 and m["runs"] else None
    parts["reliability"] = max(0.0, 100.0 * (1 - m["fail_rate"] / cfg.wei_fail_ceiling)) if m["fail_rate"] is not None else None
    sh = m["agent_share"]
    if len(sh) >= 2:
        ideal = 1 / len(sh)
        parts["balance"] = 100.0 if sh[0][1] <= ideal else max(0.0, 100.0 * (1 - sh[0][1]) / (1 - ideal))
    elif len(sh) == 1:
        parts["balance"] = 0.0
    else:
        parts["balance"] = None
    w = {"cost": 0.4, "throughput": 0.3, "reliability": 0.2, "balance": 0.1}
    total = None if any(v is None for v in parts.values()) else sum(parts[k] * w[k] for k in w)
    return {"parts": parts, "total": total}


# ----------------------------------------------------------------------------- formatting

def usd(x):
    return "n/a" if x is None else f"${x:,.2f}"


def pct(x):
    return "n/a" if x is None else f"{100 * x:.1f}%"


def num(x, d=1):
    if x is None:
        return "n/a"
    return f"{x:,.{d}f}" if isinstance(x, float) else f"{x:,}"


def mtok(x):
    return "n/a" if x is None else f"{x / 1e6:,.2f}M"


def delta(a, b, fmt):
    if a is None or b is None:
        return "n/a"
    if b == 0:
        return "n/a (prev 0)"
    return f"{(a - b) / b * 100:+.0f}%"


def baseline_cohort(model):
    rows, status = [], defaultdict(int)
    allruns = {}
    for key, (idents, merged_exp, sha, runs_e, io_e, cr_e, cw_e) in BASELINE.items():
        p = model.prs.get(key)
        if not p:
            rows.append((key, idents, "MISSING", None))
            continue
        got = {"runs": len(p["runs"]), "io": sum(r["io"] for r in p["runs"]),
               "cr": sum(r["tok"]["cache_read_tokens"] for r in p["runs"]),
               "cw": sum(r["tok"]["cache_write_tokens"] for r in p["runs"]),
               "merged": iso(p["merged_at"]), "sha": (p["gh"].get("merge_commit_sha") or "")[:8],
               "linked": sorted(model.issues[i]["identifier"] for i in p["issue_ids"] if i in model.issues),
               "usd": sum(r["usd"] for r in p["runs"]), "cov": coverage(p["runs"])}
        exp = {"runs": runs_e, "io": io_e, "cr": cr_e, "cw": cw_e, "merged": merged_exp, "sha": sha, "linked": sorted(idents)}
        ok = all(got[k] == exp[k] for k in exp)
        for r in p["runs"]:
            allruns[r["id"]] = r
        rows.append((key, idents, "MATCH" if ok else "DIFF", (got, exp)))
    for r in allruns.values():
        status[r["status"]] += 1
        status["metered"] += int(r["metered"])
    st_ok = all(status.get(k, 0) == v for k, v in BASELINE_STATUS.items())
    return rows, dict(status), st_ok, list(allruns.values())


def deadline_metrics(model, start, end, snapshot_current):
    issues = [i for i in model.issues.values() if i.get("assignee_type") == "agent"
              and i.get("status") not in {"backlog", "todo", "done", "cancelled"}
              and i.get("status_category") not in {"unstarted", "done", "closed", "cancelled"}]
    current = None
    if issues and snapshot_current:
        deadlines = [i["due_date"] for i in issues if i.get("due_date")]
        instants = [parse_ts(v) if len(v) > 10 else
                    dt.datetime.fromisoformat(v).replace(tzinfo=dt.timezone.utc) + dt.timedelta(days=1)
                    for v in deadlines]
        current = sum(v > end for v in instants) / len(issues)
    slips = [v["seconds"] / 3600 for i in model.issues.values()
             for v in i.get("deadline_slips", []) if v.get("seconds") is not None and start <= parse_ts(v["at"]) < end]
    return current, statistics.median(slips) if slips else None


def render_markdown(model, cfg):
    snap, prov = model.snap, model.pricing.provenance
    cur_s, cur_e = model.window(0)
    prv_s, prv_e = model.window(7)
    cur, prv = model.metrics(cur_s, cur_e, cfg), model.metrics(prv_s, prv_e, cfg)
    L = []
    L.append("## V2 priced scorecard (RC-146)")
    L.append("")
    L.append(f"As of **{ict(model.asof)}** · this week = {ict(cur_s)} → {ict(cur_e)} · last week = {ict(prv_s)} → {ict(prv_e)}.")
    L.append(f"Snapshot `{snap['schema']}` captured {snap['captured_at']} · {len(model.runs)} unique runs · "
             f"{len(model.issues)} issues · {len(model.prs)} linked PRs. Pricing `{prov.get('repo','?')}@{prov.get('commit','?')[:12]}` "
             f"`{prov['path']}` sha256 `{prov['sha256'][:16]}…` ({prov['entries']} models).")
    L.append("")
    L.append("USD is **matched USD**: only usage rows whose exact model and every non-zero token class have a pinned rate. "
             "Unpriced tokens are listed, never counted as $0. Server `cost_usd_ticks` is ignored (see false-zero check).")
    L.append("")
    L.append("### Headline (this week vs last week)")
    L.append("")
    L.append("| Metric | This week | Last week | Δ |")
    L.append("|---|---:|---:|---:|")

    def row(name, a, b, f):
        L.append(f"| {name} | {f(a)} | {f(b)} | {delta(a, b, f)} |")
    cc, pc = cur["coverage"], prv["coverage"]

    def urow(name, a, b, ca, cb):
        L.append(f"| {name} | {usd_cov(a, ca)} | {usd_cov(b, cb)} | {delta(a, b, usd)} |")
    urow("Matched USD (terminal runs)", cur["usd"], prv["usd"], cc, pc)
    row("Token price coverage", cc["token_coverage"], pc["token_coverage"], pct)
    current_deadline, slip = deadline_metrics(model, cur_s, cur_e, model.asof == parse_ts(snap["captured_at"]))
    _, last_slip = deadline_metrics(model, prv_s, prv_e, False)
    row("Agent-owned active issues with a current deadline", current_deadline, None, pct)
    row("Median deadline slip (hours)", slip, last_slip, lambda x: num(x, 2))
    row("**Deliveries** (GitHub-confirmed merge into default branch)", len(cur["merged"]), len(prv["merged"]), num)
    row("… excluded: merged into a non-default branch", len(cur["merged_nondefault"]), len(prv["merged_nondefault"]), num)
    row("… excluded: merge not readable on GitHub (Multica time only)", len(cur["merged_fallback"]), len(prv["merged_fallback"]), num)
    row("… excluded: GitHub merge, base branch not recorded", len(cur["merged_gh_unknown_base"]), len(prv["merged_gh_unknown_base"]), num)
    row("Closed issues (reached done)", len(cur["closed"]), len(prv["closed"]), num)
    urow("**USD / delivery**", cur["usd_per_pr"], prv["usd_per_pr"], cc, pc)
    urow("USD / closed issue", cur["usd_per_issue"], prv["usd_per_issue"], cc, pc)
    row("Linked issues / delivery", cur["issues_per_pr"], prv["issues_per_pr"], lambda x: num(x, 2))
    row("Deliveries / closed issue", cur["prs_per_closed_issue"], prv["prs_per_closed_issue"], lambda x: num(x, 2))
    row("Runs / delivery", cur["runs_per_pr"], prv["runs_per_pr"], num)
    row("IO tokens / delivery", cur["io_per_pr"], prv["io_per_pr"], mtok)
    row("Cache-read tokens / delivery", cur["cr_per_pr"], prv["cr_per_pr"], mtok)
    row("Cache hit, priced rows", cur["cache_hit_priced"], prv["cache_hit_priced"], pct)
    row("Cache hit, all rows (incl. unpriced)", cur["cache_hit_all"], prv["cache_hit_all"], pct)
    row("Cache-read USD (priced rows)", cur["cache_read_usd"], prv["cache_read_usd"], usd)
    row("Cache-write USD (priced rows)", cur["cache_write_usd"], prv["cache_write_usd"], usd)
    row("Matched cache USD (read + write)", cur["cache_matched_usd"], prv["cache_matched_usd"], usd)
    row("Terminal runs", cur["runs"], prv["runs"], num)
    row("Fail % (failed / terminal)", cur["fail_rate"], prv["fail_rate"], pct)
    row("Wasted USD % (failed+cancelled)", (cur["wasted_usd"] / cur["usd"]) if cur["usd"] else None,
        (prv["wasted_usd"] / prv["usd"]) if prv["usd"] else None, pct)
    row("Non-issue (chat/autopilot) USD %", (cur["non_issue_usd"] / cur["usd"]) if cur["usd"] else None,
        (prv["non_issue_usd"] / prv["usd"]) if prv["usd"] else None, pct)
    row("Closed issues ≥ $10", cur["issue_ge10"], prv["issue_ge10"], pct)
    row("Closed issues ≥ $20", cur["issue_ge20"], prv["issue_ge20"], pct)
    row("Closed issues ≥ 20 runs", cur["issue_ge20runs"], prv["issue_ge20runs"], pct)
    row("Human touches / delivery", cur["human_touches_per_pr"], prv["human_touches_per_pr"], num)
    row("First-pass review rate (deliveries)", cur["first_pass_rate"], prv["first_pass_rate"], pct)
    row(f"Product share of agent seconds (target ≥ {cfg.product_target:.0%})", cur["category_share"]["Product"], prv["category_share"]["Product"], pct)
    row("Product share of deliveries", cur["product_delivery_share"], prv["product_delivery_share"], pct)
    row("WEI (0-100)", cur["wei"]["total"], prv["wei"]["total"], num)
    L.append("")
    L.append("Every per-PR figure (USD, runs, tokens, issues, touches, first pass, distributions, WEI) divides by deliveries only. "
             "`≥` marks a lower bound: some tokens in the numerator have no price. `UNPRICED` means none do. n/a = empty denominator.")
    L.append("")
    d_s, d_e = model.window(0, 1)
    p_s, p_e = model.window(1, 1)
    day, pday = model.metrics(d_s, d_e, cfg), model.metrics(p_s, p_e, cfg)
    L.append(f"Same ICT time-of-day, last 24h ({ict(d_s)} → {ict(d_e)}) vs prior 24h:")
    L.append("")
    L.append("| Metric | Last 24h | Prior 24h | Δ |")
    L.append("|---|---:|---:|---:|")
    urow("Matched USD", day["usd"], pday["usd"], day["coverage"], pday["coverage"])
    row("Token price coverage", day["coverage"]["token_coverage"], pday["coverage"]["token_coverage"], pct)
    row("Deliveries", len(day["merged"]), len(pday["merged"]), num)
    row("Excluded merges (non-default or unverified)", len(day["excluded"]), len(pday["excluded"]), num)
    row("Closed issues", len(day["closed"]), len(pday["closed"]), num)
    urow("USD / delivery", day["usd_per_pr"], pday["usd_per_pr"], day["coverage"], pday["coverage"])
    urow("USD / closed issue", day["usd_per_issue"], pday["usd_per_issue"], day["coverage"], pday["coverage"])
    row("Runs / delivery", day["runs_per_pr"], pday["runs_per_pr"], num)
    row("Cache hit, priced rows", day["cache_hit_priced"], pday["cache_hit_priced"], pct)
    row("Matched cache USD (read + write)", day["cache_matched_usd"], pday["cache_matched_usd"], usd)
    row("Fail %", day["fail_rate"], pday["fail_rate"], pct)
    L.append("")
    for label, m in (("This week", cur), ("Last week", prv), ("Last 24h", day), ("Prior 24h", pday)):
        empty = []
        if not m["runs"]:
            empty.append("no terminal runs")
        if not m["merged"]:
            empty.append("no deliveries → per-PR ratios n/a")
        if not m["closed"]:
            empty.append("no closed issues → per-issue ratios n/a")
        if empty:
            L.append(f"- **Empty window ({label}):** " + "; ".join(empty) + ".")
    L.append("")
    L.append("### Product / Meta / Unknown (RC-51 G4), this week")
    L.append("")
    L.append(f"Product = issue project title matches `{model.product_re.pattern}`; Meta = any other project; Unknown = chat or "
             "non-issue runs, issues without a project, or projects missing from the snapshot. Unknown stays in the denominator. "
             "Seconds are `completed_at − started_at` per run; concurrent runs each count.")
    L.append("")
    L.append("| Category | Agent hours | Share of agent seconds | Deliveries | Share of deliveries |")
    L.append("|---|---:|---:|---:|---:|")
    for c in CATEGORIES:
        dsh = (cur["category_deliveries"][c] / len(cur["merged"])) if cur["merged"] else None
        L.append(f"| {c} | {cur['category_seconds'][c] / 3600:,.1f} | {pct(cur['category_share'][c])} | {cur['category_deliveries'][c]} | {pct(dsh)} |")
    ps = cur["category_share"]["Product"]
    verdict = "n/a (no timed runs)" if ps is None else ("MEETS" if ps >= cfg.product_target else "BELOW")
    L.append("")
    if model.product_re.pattern == UNSET_PATTERN:
        verdict = "not configured"
    L.append(f"G4 product ≥ {cfg.product_target:.0%} of agent seconds: **{verdict}**. Runs without start/end times (not in seconds): {cur['untimed_runs']}.")
    L.append("")
    L.append("### Price coverage and missing models")
    L.append("")
    L.append("| Window | Runs | Priced | Partial | Unpriced | Unmetered (no usage) | In-flight (excluded) | Priced tokens | Unpriced tokens |")
    L.append("|---|---:|---:|---:|---:|---:|---:|---:|---:|")
    for label, m in (("This week", cur), ("Last week", prv)):
        c = m["coverage"]
        L.append(f"| {label} | {c['runs']} | {c['priced']} | {c['partial']} | {c['unpriced']} | {c['unmetered']} | "
                 f"{m['inflight']} | {mtok(c['priced_tokens'])} | {mtok(c['unpriced_tokens'])} |")
    L.append("")
    miss = defaultdict(lambda: [0, 0])
    for i, m in enumerate((cur, prv)):
        for k, v in m["coverage"]["missing"].items():
            miss[k][i] += v
    if miss:
        L.append("| Missing price (model, reason) | Tokens this week | Tokens last week |")
        L.append("|---|---:|---:|")
        for k in sorted(miss):
            L.append(f"| `{k}` | {mtok(miss[k][0])} | {mtok(miss[k][1])} |")
    else:
        L.append("No missing prices in either window.")
    L.append("")
    L.append("### Distributions (this week, matched USD)")
    L.append("")
    L.append("Per-item USD is a lower bound for any item below 100% token coverage (see the per-PR table).")
    L.append("")
    L.append("| Population | n | Mean | P50 | P90 | P95 | P99 | Max | P95÷P50 | Top-5 avg | Gini |")
    L.append("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
    for label, vals in (("USD per delivery (attributed)", [c for _, c, _ in cur["pr_cost"]]),
                        ("USD per closed issue (lifetime)", [c for _, c, _, _ in cur["issue_cost"]]),
                        ("Runs per closed issue", [n for _, _, n, _ in cur["issue_cost"]])):
        d = dist(vals)
        f = (lambda x: num(x, 1)) if label.startswith("Runs") else usd
        if d is None:
            L.append(f"| {label} | 0 | n/a | n/a | n/a | n/a | n/a | n/a | n/a | n/a | n/a |")
        else:
            L.append(f"| {label} | {d['n']} | {f(d['mean'])} | {f(d['p50'])} | {f(d['p90'])} | {f(d['p95'])} | {f(d['p99'])} | "
                     f"{f(d['max'])} | {num(d['p95_p50'], 2)} | {f(d['top5_avg'])} | {num(d['gini'], 2)} |")
    L.append("")
    def pr_rows(items, shared):
        for key, c, cov in sorted(items, key=lambda x: (-x[1], x[0])):
            p = model.prs[key]
            base = "unknown" if p["delivery"] == "unknown" else f"`{p['base_ref']}`" + (" (default)" if p["delivery"] == "default" else " (**non-default**)")
            src = "GitHub" if p["merge_source"] == "github" else "Multica only"
            L.append(f"| {key} | {src} | {base} | {model.pr_category(p)} | {usd_cov(c, cov)} | {cov['runs']} | {shared.get(key, '—')} | "
                     f"{pct(cov['token_coverage'])} | {', '.join(cov['missing']) or '—'} |")
    hdr = ("| {} | Merge time source | Base branch | Category | Matched USD | Runs | Shared runs | Token coverage | Missing |",
           "|---|---|---|---|---:|---:|---:|---:|---|")
    if cur["pr_cost"]:
        L.append(hdr[0].format("Delivery (this week)"))
        L.append(hdr[1])
        pr_rows(cur["pr_cost"], cur["shared_runs"])
        L.append("")
        if cur["overlap"]:
            L.append(f"**Overlapping attribution:** a run on an issue linked to several deliveries counts toward each. Per-delivery costs "
                     f"sum to {usd(cur['attributed_sum_usd'])} but cover only {usd(cur['attributed_unique_usd'])} of unique runs, "
                     "so do not add them. Shared pairs: " + "; ".join(
                         f"{a} ∩ {b} {n} runs ({usd(u)})" for a, b, n, u in cur["overlap"]) + ".")
            L.append("")
    if cur["excluded_cost"]:
        L.append("Merged this week but **not counted as deliveries** (attributed cost shown for transparency only):")
        L.append("")
        L.append(hdr[0].format("Excluded merge"))
        L.append(hdr[1])
        pr_rows(cur["excluded_cost"], {})
        L.append("")
    L.append("### Prompt cache hit by (model, agent), this week")
    L.append("")
    L.append(f"`cache_hit = cache_read / (input + cache_read + cache_write)` (same formula in the RC-50 lines). Audited cohorts have ≥ {cfg.cache_min_tokens / 1e6:.0f}M total tokens; "
             f"below {cfg.cache_hit_floor:.0%} is flagged.")
    L.append("")
    L.append("| Model | Agent | Total tokens | Cache hit | Cache-read USD | Cache-write USD | Matched cache USD | Flag |")
    L.append("|---|---|---:|---:|---:|---:|---:|---|")
    elig = [c for c in cur["cache"] if c["eligible"]]
    for c in sorted(elig, key=lambda c: -c["total"]):
        L.append(f"| `{c['model']}` | {c['agent']} | {mtok(c['total'])} | {pct(c['hit'])} | {cache_cells(c['cache_usd'])} | {'**<' + format(cfg.cache_hit_floor, '.0%') + '**' if c['flag'] else 'ok'} |")
    if not elig:
        L.append("| — | — | — | — | — | — | — | no cohort ≥ threshold |")
    small = len(cur["cache"]) - len(elig)
    L.append("")
    L.append(f"{small} smaller cohort(s) not audited.")
    L.append("")
    L.append("### WEI (Workspace Efficiency Index)")
    L.append("")
    L.append("| Part (weight) | This week | Last week | Normalization |")
    L.append("|---|---:|---:|---|")
    L.append(f"| Cost (40%) | {num(cur['wei']['parts']['cost'])} | {num(prv['wei']['parts']['cost'])} | 100 at ≤ ${cfg.wei_usd_per_pr_target:g}/delivery, 0 at ≥ 10×, log-linear; n/a if token coverage < {cfg.wei_min_coverage:.0%} or 0 deliveries |")
    L.append(f"| Throughput (30%) | {num(cur['wei']['parts']['throughput'])} | {num(prv['wei']['parts']['throughput'])} | 100 × (deliveries/day ÷ {cfg.wei_prs_per_day_target:g}), capped 100 |")
    L.append(f"| Reliability (20%) | {num(cur['wei']['parts']['reliability'])} | {num(prv['wei']['parts']['reliability'])} | 100 × (1 − fail% ÷ {cfg.wei_fail_ceiling:.0%}), floor 0 |")
    L.append(f"| Balance (10%) | {num(cur['wei']['parts']['balance'])} | {num(prv['wei']['parts']['balance'])} | 100 × (1 − top-agent token share) ÷ (1 − 1/active agents) |")
    L.append(f"| **WEI** | **{num(cur['wei']['total'])}** | **{num(prv['wei']['total'])}** | n/a when any part is n/a (no partial index) |")
    L.append("")
    if cur["agent_share"]:
        L.append("Top agent token share this week: " + ", ".join(f"{a} {pct(s)}" for a, s in cur["agent_share"][:3]) + ".")
        L.append("")
    if BASELINE:
        L.append("### Baseline cohort")
        L.append("")
        L.append("Attribution: runs on the PR's linked issues (no shared parent), terminal, `completed_at ≤ GitHub merged_at`, deduped by run id.")
        L.append("")
        L.append("| PR | Issues | Merged (UTC, GitHub) | Merge SHA | Runs | IO | Cache read | Cache write | Matched USD | Token coverage | Baseline |")
        L.append("|---|---|---|---|---:|---:|---:|---:|---:|---:|---|")
        rows, status, st_ok, b_runs = baseline_cohort(model)
        for key, idents, verdict, gx in rows:
            if gx is None:
                L.append(f"| {key} | {'+'.join(idents)} | — | — | — | — | — | — | — | — | MISSING |")
                continue
            g, e = gx
            diff = "" if verdict == "MATCH" else " (" + ", ".join(f"{k} {g[k]}≠{e[k]}" for k in e if g[k] != e[k]) + ")"
            L.append(f"| {key} | {'+'.join(g['linked'])} | {g['merged']} | `{g['sha']}` | {g['runs']} | {g['io']:,} | {g['cr']:,} | "
                     f"{g['cw']:,} | {usd_cov(g['usd'], g['cov'])} | {pct(g['cov']['token_coverage'])} | {verdict}{diff} |")
        bcov = coverage(b_runs)
        L.append("")
        L.append(f"Run status: completed {status.get('completed', 0)}, failed {status.get('failed', 0)}, cancelled {status.get('cancelled', 0)}, "
                 f"metered {status.get('metered', 0)} of {len(b_runs)} → {'MATCH' if st_ok else 'DIFF'} vs baseline "
                 f"{BASELINE_STATUS}. Matched USD {usd_cov(sum(r['usd'] for r in b_runs), coverage(b_runs))}; unpriced: "
                 + (", ".join(f"`{k}` {mtok(v)}" for k, v in bcov["missing"].items()) or "none") + ".")
        L.append("")
    L.append("### Data quality checks")
    L.append("")
    fz = [(i["identifier"], i["server_usage"]) for i in model.issues.values() if i.get("server_usage")
          and (i["server_usage"].get("cost_usd_ticks") or 0) == 0
          and sum(int(i["server_usage"].get(k) or 0) for k in ("total_input_tokens", "total_output_tokens", "total_cache_read_tokens")) > 0]
    with_tokens = [i for i in model.issues.values() if i.get("server_usage")
                   and sum(int(i["server_usage"].get(k) or 0) for k in ("total_input_tokens", "total_output_tokens", "total_cache_read_tokens")) > 0]
    L.append(f"- False zero: {len(fz)}/{len(with_tokens)} issues with tokens report server `cost_usd_ticks=0`; this report prices tokens itself.")
    src = defaultdict(int)
    for r in model.runs:
        src["+".join(sorted(r.get("sources", [])))] += 1
    L.append(f"- Run sources (dedup by id): " + ", ".join(f"{k} {v}" for k, v in sorted(src.items())) + f"; duplicate rows dropped {model.dup_runs}.")
    unrep = sum(1 for r in model.runs if r["terminal"] and not r["metered"])
    L.append(f"- Incomplete usage: {unrep} terminal run(s) with no usage rows (counted as runs, excluded from priced tokens).")
    if model.parent_excluded:
        L.append("- Shared parent excluded from PR attribution: " + ", ".join(f"{i} on {k}" for k, i in sorted(model.parent_excluded)) + ".")
    meta_only = sorted(k for k, p in model.prs.items() if p["via"] == {"metadata.submission_pr"})
    via_meta = sorted(f"{model.issues[i]['identifier']}→{k}" for k, p in model.prs.items() for i in p["issue_ids"]
                      if model.issues[i].get("submission_pr") == k and not any(x["key"] == k for x in model.issues[i].get("prs", [])))
    L.append(f"- PR links added from `metadata.submission_pr` only: {', '.join(via_meta) or 'none'}" + (f" (PRs known only via metadata: {', '.join(meta_only)})" if meta_only else "") + ".")
    if model.pr_mismatch:
        L.append("- Merge cutoff corrections (Multica PR snapshot vs GitHub): " + "; ".join(
            f"{k} snapshot {s}/{a or 'unmerged'} → GitHub {b or 'unmerged'}" for k, s, a, b in sorted(model.pr_mismatch)) + ".")
    unv = sorted(k for k, p in model.prs.items() if not p["verified"])
    reasons = sorted({(model.prs[k]["gh"].get("error") or "missing").split("\n")[0][:60] for k in unv})
    L.append(f"- GitHub-unverified PRs (Multica snapshot merge time used): {', '.join(unv) or 'none'}" + (f" — reason: {'; '.join(reasons)}" if unv else "") + ".")
    dm = sorted(i["identifier"] for i in model.issues.values() if i.get("done_at_missing"))
    L.append(f"- Done issues without a timeline done transition (excluded from closed counts): {', '.join(dm) or 'none'}.")
    L.append("- Reverted-PR waste is not detected (no revert signal in snapshot); wasted USD covers failed + cancelled runs only.")
    for w in snap.get("warnings", []):
        L.append(f"- Collector warning: {w}")
    L.append("")
    L.append("### Definitions")
    L.append("")
    L.append("- Windows are half-open `[start, end)` in UTC, shown in ICT; a run belongs to the window of its `completed_at`.")
    L.append("- Delivery = linked PR whose GitHub `merged_at` is in the window and whose base is the repo default branch (`base.repo.default_branch`). "
             "Merges into other branches and merges GitHub would not show us are listed as excluded and never enter a denominator.")
    L.append("- USD / delivery and USD / closed issue divide all matched USD in the window by deliveries / closed issues. "
             "Both are lower bounds while token coverage is below 100%.")
    L.append("- Cache hit = cache_read ÷ (input + cache_read + cache_write). The priced-rows rate is the one paired with cache USD.")
    L.append("- Per-PR distribution uses attributed cost (merge-time rule above); per-issue distribution uses lifetime cost of issues closed in the window.")
    L.append("- Closed issue = current status `done` with its last transition to `done` inside the window. Deliveries are defined above.")
    L.append("- Human touches = member-authored comments and activities on linked issues up to merge. First pass = no review→rework status transition before merge.")
    L.append("- Quantiles: linear interpolation (type 7). Gini on per-item USD. Fail % = failed ÷ terminal runs.")
    return "\n".join(L) + "\n", cur, prv


def render_digest(cur, prv):
    """RC-114 health-pulse lines (exactly 3 when non-empty). Empty string = stay silent."""
    if not cur["merged"] and not cur["runs"]:
        return ""
    cov = cur["coverage"]
    ex = []
    if cur["merged_nondefault"]:
        ex.append(f"{len(cur['merged_nondefault'])} non-default")
    if cur["merged_fallback"]:
        ex.append(f"{len(cur['merged_fallback'])} unverified")
    if cur["merged_gh_unknown_base"]:
        ex.append(f"{len(cur['merged_gh_unknown_base'])} base unknown")
    lines = [
        f"- 💵 7d: {usd_cov(cur['usd'], cov)} matched ({pct(cov['token_coverage'])} tokens priced) · "
        f"{usd_cov(cur['usd_per_pr'], cov)}/delivery ({delta(cur['usd_per_pr'], prv['usd_per_pr'], usd)} WoW) · "
        f"{usd_cov(cur['usd_per_issue'], cov)}/closed issue",
        f"- 📦 {len(cur['merged'])} deliveries" + (f" (excluded: {', '.join(ex)})" if ex else "") + " · "
        f"{len(cur['closed'])} closed issues · {num(cur['runs_per_pr'])} runs/delivery · fail {pct(cur['fail_rate'])} · "
        f"product {pct(cur['category_share']['Product'])} of agent time · WEI {num(cur['wei']['total'])}",
    ]
    third = [f"🧊 cache {pct(cur['cache_hit_priced'])} = {usd(cur['cache_read_usd'])} read + {usd(cur['cache_write_usd'])} write "
             f"= {usd(cur['cache_matched_usd'])}"]
    flags = [f"{c['model']}/{c['agent']} {pct(c['hit'])}" for c in cur["cache"] if c["flag"]]
    missing = sorted({k.split(' (')[0] for k in cur["coverage"]["missing"]})
    if flags:
        third.append("⚠️ cache <70%: " + ", ".join(flags[:2]))
    if missing:
        third.append("⚠️ UNPRICED: " + ", ".join(missing[:3]))
    lines.append("- " + " · ".join(third))
    return "\n".join(lines) + "\n"


def render_checkpoint(model, cur):
    """RC-50 checkpoint: one totals line, one line per (agent, model) cohort, one line per agent's current config."""
    agg = defaultdict(lambda: {"runs": set(), "usd": 0.0, "tok": 0, "unpriced": 0, "priced": 0, "cr": 0, "inp": 0, "cw": 0,
                               "cr_usd": 0.0, "cw_usd": 0.0})
    s, e = cur["start"], cur["end"]
    for r in model.runs:
        if not (r["terminal"] and r["t"] and s <= r["t"] < e):
            continue
        for x in r.get("usage") or []:
            a = agg[(model.agent_name(r.get("agent_id")), x.get("model") or "<none>")]
            a["runs"].add(r["id"])
            n = sum(int(x.get(k) or 0) for k, _ in TOKEN_CLASSES)
            v, status, _ = model.pricing.price_row(x)
            a["tok"] += n
            a["cr"] += int(x.get("cache_read_tokens") or 0)
            a["inp"] += int(x.get("input_tokens") or 0)
            a["cw"] += int(x.get("cache_write_tokens") or 0)
            if status == "priced":
                a["usd"] += v
                a["priced"] += n
                cu = model.pricing.cache_usd(x)
                a["cr_usd"] += cu[0]
                a["cw_usd"] += cu[1]
            else:
                a["unpriced"] += n
    # pricing=priced -> usd is exact (a real 0 rate prints usd=0.0000); partial -> usd_matched is a lower bound and
    # usd=UNKNOWN; unpriced -> usd=UNPRICED. Unpriced work never prints as 0.
    unpriced_tot = cur["coverage"]["unpriced_tokens"]
    hp = cur["cache_hit_priced"]
    out = [f"rc50 window={iso(s)}..{iso(e)} usd_matched={cur['usd']:.4f} "
           f"usd_total={'UNKNOWN' if unpriced_tot else format(cur['usd'], '.4f')} unpriced_tokens={unpriced_tot} "
           f"token_coverage={'n/a' if cur['coverage']['token_coverage'] is None else format(cur['coverage']['token_coverage'], '.4f')} "
           f"cache_hit_priced={'n/a' if hp is None else format(hp, '.4f')} cache_read_usd={cur['cache_read_usd']:.4f} "
           f"cache_write_usd={cur['cache_write_usd']:.4f} cache_matched_usd={cur['cache_matched_usd']:.4f} "
           f"cache_hit_formula=read/(input+read+write) pricing_sha256={model.pricing.provenance['sha256']}"]
    for (agent, mdl), a in sorted(agg.items(), key=lambda kv: (kv[1]["unpriced"] > 0 and kv[1]["priced"] == 0, -kv[1]["usd"], kv[0])):
        hit = cache_hit({"input_tokens": a["inp"], "cache_read_tokens": a["cr"], "cache_write_tokens": a["cw"]})
        state = "priced" if not a["unpriced"] else ("unpriced" if not a["priced"] else "partial")
        usd_s = (f"usd={a['usd']:.4f}" if state == "priced" else "usd=UNPRICED" if state == "unpriced"
                 else f"usd=UNKNOWN usd_matched={a['usd']:.4f}")
        cache_s = (f"cache_read_usd={a['cr_usd']:.4f} cache_write_usd={a['cw_usd']:.4f} cache_matched_usd={a['cr_usd'] + a['cw_usd']:.4f}"
                   if state == "priced" else
                   "cache_read_usd=UNPRICED cache_write_usd=UNPRICED cache_matched_usd=UNPRICED" if state == "unpriced" else
                   f"cache_read_usd=UNKNOWN cache_write_usd=UNKNOWN cache_matched_usd>={a['cr_usd'] + a['cw_usd']:.4f}")
        out.append(f"rc50 agent={agent.replace(' ', '_')} model={mdl} runs={len(a['runs'])} pricing={state} {usd_s} "
                   f"tokens={a['tok']} unpriced_tokens={a['unpriced']} cache_hit={'n/a' if hit is None else format(hit, '.4f')} {cache_s}")
    for ag in sorted(model.agents.values(), key=lambda x: x["name"]):
        out.append(f"rc50 agent_config agent={ag['name'].replace(' ', '_')} model={ag.get('model') or 'ABSENT'} "
                   f"thinking_level={ag.get('thinking_level') or 'ABSENT'} source=agent_list_at_capture (not per-run)")
    return "\n".join(out) + "\n"


TASK_COLUMNS = ("run_id", "attempt", "issue", "category", "agent", "status", "started_at", "completed_at", "seconds",
                "provider", "model", "effort", "preset_revision", "input_tokens", "output_tokens", "cache_read_tokens",
                "cache_write_tokens", "pricing", "usd")


def render_tasks(model, cur):
    """RC-50 task/attempt join, one TSV row per (run, usage row) in the window. Fields the run record does not carry are
    written as ABSENT: V2 runs record no effort or preset revision, and unmetered runs record no provider/model/tokens."""
    s, e = cur["start"], cur["end"]
    out = ["\t".join(TASK_COLUMNS)]
    for r in sorted(model.runs, key=lambda r: (r.get("completed_at") or "", r["id"])):
        if not (r["terminal"] and r["t"] and s <= r["t"] < e):
            continue
        st, en = parse_ts(r.get("started_at")), parse_ts(r.get("completed_at"))
        secs = f"{(en - st).total_seconds():.0f}" if st and en and en >= st else "ABSENT"
        ident = model.issues.get(r.get("issue_id"), {}).get("identifier") or ("ABSENT" if not r.get("issue_id") else r["issue_id"])
        base = [r["id"], str(r.get("attempt") if r.get("attempt") is not None else "ABSENT"), ident,
                model.issue_category(r.get("issue_id")), model.agent_name(r.get("agent_id")), r.get("status") or "ABSENT",
                r.get("started_at") or "ABSENT", r.get("completed_at") or "ABSENT", secs]
        rows = r.get("usage") or [None]
        for x in rows:
            if x is None:
                out.append("\t".join(base + ["ABSENT", "ABSENT", r.get("effort") or "ABSENT", r.get("preset_revision") or "ABSENT"]
                                      + ["ABSENT"] * 4 + ["unmetered", "ABSENT"]))
                continue
            v, status, _ = model.pricing.price_row(x)
            out.append("\t".join(base + [x.get("provider") or "ABSENT", x.get("model") or "ABSENT",
                                          r.get("effort") or "ABSENT", r.get("preset_revision") or "ABSENT"]
                                  + [str(int(x.get(k) or 0)) for k, _ in TOKEN_CLASSES]
                                  + ["priced" if status == "priced" else status, f"{v:.6f}" if status == "priced" else "UNPRICED"]))
    return "\n".join(out) + "\n"


class Cfg:
    def __init__(self, a):
        self.cache_min_tokens = a.cache_min_tokens
        self.cache_hit_floor = a.cache_hit_floor
        self.wei_usd_per_pr_target = a.wei_usd_per_pr_target
        self.wei_prs_per_day_target = a.wei_prs_per_day_target
        self.wei_fail_ceiling = a.wei_fail_ceiling
        self.wei_min_coverage = a.wei_min_coverage
        self.product_target = getattr(a, "product_target", 0.80)


def report(args):
    with open(args.snapshot) as f:
        snap = json.load(f)
    pricing = Pricing.load(args.pricing, args.pricing_meta)
    model = Model(snap, pricing, asof=args.asof, product_pattern=args.product_pattern)
    cfg = Cfg(args)
    md, cur, prv = render_markdown(model, cfg)
    md += (f"\n<sub>Inputs: snapshot sha256 `{sha256_file(args.snapshot)}` · pricing sha256 `{pricing.provenance['sha256']}` · "
           f"replay: `python3 v2_scorecard.py report --snapshot <snapshot> --pricing <pricing>`</sub>\n")
    outs = {"markdown": md, "digest": render_digest(cur, prv), "checkpoint": render_checkpoint(model, cur),
            "tasks": render_tasks(model, cur)}
    if args.format == "all":
        base = args.out or "scorecard"
        for k, ext in (("markdown", ".md"), ("digest", ".digest.md"), ("checkpoint", ".rc50.txt"), ("tasks", ".rc50-tasks.tsv")):
            with open(base + ext, "w") as f:
                f.write(outs[k])
            print(f"{base + ext} sha256={sha256_file(base + ext)}", file=sys.stderr)
    else:
        text = outs[args.format]
        if args.out:
            with open(args.out, "w") as f:
                f.write(text)
        else:
            sys.stdout.write(text)


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)
    c = sub.add_parser("collect", help="live read-only snapshot via multica CLI + gh")
    c.add_argument("--cli", default=os.environ.get("MULTICA_CLI_PATH", "multica"))
    c.add_argument("--gh", default="gh")
    c.add_argument("--workers", type=int, default=6)
    c.add_argument("--out", required=True)
    c.set_defaults(fn=collect)
    r = sub.add_parser("report", help="offline deterministic report from snapshot + pinned pricing")
    r.add_argument("--snapshot", required=True)
    r.add_argument("--pricing", required=True)
    r.add_argument("--pricing-meta", help="JSON with repo/commit/blob provenance for the pricing file")
    r.add_argument("--asof", help="RFC3339 window end (default: snapshot captured_at)")
    r.add_argument("--format", choices=("markdown", "digest", "checkpoint", "tasks", "all"), default="markdown")
    r.add_argument("--out")
    r.add_argument("--cache-min-tokens", type=int, default=5_000_000)
    r.add_argument("--cache-hit-floor", type=float, default=0.70)
    r.add_argument("--wei-usd-per-pr-target", type=float, default=5.0)
    r.add_argument("--wei-prs-per-day-target", type=float, default=5.0)
    r.add_argument("--wei-fail-ceiling", type=float, default=0.25)
    r.add_argument("--wei-min-coverage", type=float, default=0.95)
    r.add_argument("--product-pattern", default=PRODUCT_PATTERN, help="regex on project title for Product (env RC146_PRODUCT_PATTERN)")
    r.add_argument("--product-target", type=float, default=0.80)
    r.set_defaults(fn=report)
    a = ap.parse_args(argv)
    a.fn(a)


if __name__ == "__main__":
    main()
