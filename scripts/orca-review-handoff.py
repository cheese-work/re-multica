#!/usr/bin/env python3
"""Read-only Orca review handoff precheck. Read one JSON object on stdin.

Input: now (Unix seconds), pr (repo, number, head, state, mergeable, labels,
complete files list), ci (head, state, green_since), review (head, state,
idle_since, route), claims (Orca claims.json; key to Unix seconds), and handoffs
(durable accepted handoffs; same key to Unix seconds). The caller normalizes
live evidence: ci.state is green only with all required checks passing, and
review.state is idle only with no current verdict or progressing eligible
review. idle_since is the start of that continuous exact-head interval.
Use route=unavailable only for positive evidence; missing evidence is unknown.

Scan prints one candidate as "repo number head reason", or nothing. To recheck,
pass --candidate with that line and feed fresh evidence for the same PR. The
Orca caller must run the recheck within its admission lock and keep the lock
through exact-head claim/enqueue and receipt recording. It must apply its
existing author-lab rules before starting review. Neither mode writes state.
A JSON decision record goes to stderr.
"""

import argparse
from fnmatch import fnmatchcase
import json
import math
import re
import sys

REPO = "cheese-work/re-multica"
WAIT_SECONDS = 30 * 60
CLAIM_SECONDS = 3 * 60 * 60  # Orca next_pr.py claim lifetime.
SCOPE = (
    "server/internal/agentreview/*.go",
    "server/internal/handler/agent_review*.go",
    "server/internal/handler/pr_ci_handoff.go",
    "server/internal/handler/pr_review_*.go",
    "server/internal/handler/review_runtime*.go",
    "server/internal/service/runtime_fallback.go",
    "server/pkg/db/queries/agent_review.sql",
    "server/cmd/multica/cmd_issue_agent_review.go",
    ".github/workflows/no-hold.yml",
    "scripts/review-queue.py",
    "scripts/orca-review-handoff.py",
)
REASONS = {"review_stalled", "route_unavailable"}


def timestamp(value, now):
    if type(value) not in (int, float) or not math.isfinite(value) or not 0 <= value <= now:
        raise ValueError("invalid evidence timestamp")
    return value


def strings(values):
    if not isinstance(values, list) or any(not isinstance(value, str) for value in values):
        raise ValueError("expected a complete list of strings")
    return values


def precheck(evidence, candidate):
    pr = evidence["pr"]
    now = timestamp(evidence["now"], float("inf"))
    repo, number, head = pr["repo"].lower(), pr["number"], pr["head"]
    if type(number) is not int or number <= 0 or not re.fullmatch(r"[0-9a-f]{40}", head):
        raise ValueError("invalid pull request identity")

    key = f"{repo} {number} {head}"
    log = {"key": key, "checked_at": now, "claim_at": None, "handoff_at": None}
    if candidate and candidate.rsplit(" ", 1)[0] != key:
        return dict(log, reason="candidate_changed")
    if repo != REPO or not any(
        fnmatchcase(path, pattern)
        for path in strings(pr["files"])
        for pattern in SCOPE
    ):
        return dict(log, reason="out_of_scope")

    claims, handoffs = evidence["claims"], evidence["handoffs"]
    if not isinstance(claims, dict) or not isinstance(handoffs, dict):
        raise ValueError("expected claim and handoff maps")
    if key in claims:
        log["claim_at"] = timestamp(claims[key], now)
    if key in handoffs:
        log["handoff_at"] = timestamp(handoffs[key], now)
    log["claimed"] = log["claim_at"] is not None and now - log["claim_at"] < CLAIM_SECONDS
    if log["claimed"]:
        return dict(log, reason="already_claimed")
    if log["handoff_at"] is not None:
        return dict(log, reason="already_handed_off")
    if pr["state"] != "OPEN" or pr["mergeable"] != "MERGEABLE" or "hold" in {
        label.casefold() for label in strings(pr["labels"])
    }:
        return dict(log, reason="pr_ineligible")

    ci, review = evidence["ci"], evidence["review"]
    if ci["head"] != head or ci["state"] != "green":
        return dict(log, reason="required_ci_unverified")
    green_since = timestamp(ci["green_since"], now)
    if review["head"] != head or review["state"] != "idle":
        return dict(log, reason="review_ineligible")
    if review["route"] == "unavailable":
        return dict(log, reason="route_unavailable", green_since=green_since)

    eligible_since = max(green_since, timestamp(review["idle_since"], now))
    reason = "review_stalled" if now - eligible_since >= WAIT_SECONDS else "waiting"
    return dict(log, reason=reason, eligible_since=eligible_since)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidate", help="previous scan output, as one argument")
    args = parser.parse_args()
    try:
        if args.candidate is not None:
            parts = args.candidate.split(" ")
            if len(parts) != 4 or parts[-1] not in REASONS:
                raise ValueError("expected the previous scan output")
        decision = precheck(json.load(sys.stdin), args.candidate)
    except (AttributeError, KeyError, TypeError, ValueError, OverflowError):
        print(json.dumps({"reason": "invalid_evidence"}), file=sys.stderr)
        return 2

    print(json.dumps(decision), file=sys.stderr)
    if decision["reason"] in REASONS:
        print(f"{decision['key']} {decision['reason']}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
