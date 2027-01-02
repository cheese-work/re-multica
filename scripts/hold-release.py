#!/usr/bin/env python3
"""Log release evidence for one held PR. Reads GitHub and Multica through their CLIs.

For an owner card, include a standalone Hold-release-for: <PR URL>@<head SHA>
in the card text. Use one question with ID hold and explicit choice IDs release,
release-after-review-ci, and keep as applicable. Use labels "Gỡ hold" and
"Gỡ hold khi review PASS và CI xanh" for the release choices. Free text needs
human review.
"""

import argparse
import json
import os
import re
import subprocess

PR = r"[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]*[A-Za-z0-9][A-Za-z0-9_.-]*#[1-9][0-9]*"
SHA = r"[0-9a-f]{40}"
CARD = r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}"


def condition(body):
    lines = []
    fence = ""
    in_comment = False
    for line in (body or "").splitlines():
        marker = re.match(r"^ {0,3}(`{3,}|~{3,})", line)
        if marker and not in_comment:
            token = marker[1]
            if not fence:
                fence = token
            elif token.startswith(fence) and not line[marker.end():].strip():
                fence = ""
            continue
        if not fence and not in_comment and line.startswith("Hold-until:"):
            lines.append(line)
        if not fence and "<!--" in line:
            in_comment = True
        if not fence and "-->" in line:
            in_comment = False
    if len(lines) != 1:
        return None, None
    match = re.fullmatch(rf"Hold-until: (?:(review-pass)|merged ({PR})|cheese (https://\S+))", lines[0])
    if not match:
        return None, None
    if match[1]:
        return "review-pass", None
    if match[2]:
        return "merged", match[2]
    return "cheese", match[3]


def card_proof(comments, card_id, owner, pr_url, head):
    entries = {entry["id"]: entry for entry in comments}
    card = entries.get(card_id, {})
    answer = entries.get(card.get("question_answer_comment_id"), {})
    question = card.get("question") or {}
    payload = answer.get("question_answer") or {}
    if (
        card.get("question_dismissed") or card.get("question_closed_by_issue")
        or answer.get("author_type") != "member" or answer.get("author_id") != owner
        or answer.get("actor_source") != "session" or answer.get("parent_id") != card_id
        or payload.get("question_comment_id") != card_id
        or any(payload.get(key) for key in ("note", "annotations", "instruction_rewrite"))
    ):
        return None
    if f"Hold-release-for: {pr_url}@{head}" not in question.get("text", "").splitlines():
        return None
    questions = question.get("questions", [])
    answers = payload.get("answers", [])
    if len(questions) != 1 or questions[0]["id"] != "hold" or len(answers) != 1:
        return None
    selected = answers[0].get("option_ids")
    if answers[0].get("question_id") != "hold" or selected not in (["release"], ["release-after-review-ci"]):
        return None
    labels = {option["id"]: option["label"] for option in questions[0]["options"]}
    expected = {"release": "Gỡ hold", "release-after-review-ci": "Gỡ hold khi review PASS và CI xanh"}
    if labels.get(selected[0]) != expected[selected[0]]:
        return None
    if any(answers[0].get(key) for key in ("other", "other_text")):
        return None
    return answer["id"], selected == ["release-after-review-ci"]


def read_json(command, *args, allowed=(0,), repo=None):
    env = dict(os.environ, GH_REPO=repo) if repo else None
    result = subprocess.run([command, *args], capture_output=True, text=True, timeout=30, env=env)
    if result.returncode not in allowed:
        raise ValueError(f"read failed ({result.returncode})")
    return json.loads(result.stdout)


def audit(args):
    repo, number = args.pr.split("#")
    gh = os.environ["MULTICA_GH_PATH"]
    board = os.environ["MULTICA_CLI_PATH"]
    endpoint = f"repos/{repo}/pulls/{number}"
    url = f"https://github.com/{repo}/pull/{number}"
    pr = read_json(gh, "api", endpoint, repo=repo)
    head = pr["head"]["sha"]
    if not re.fullmatch(SHA, head):
        raise ValueError("invalid head")
    report = {"pr": args.pr, "head": head}
    if pr["state"] != "open" or not any(label["name"] == "hold" for label in pr["labels"]):
        return dict(report, result="not_held")
    events = read_json(gh, "api", "--paginate", "--slurp",
                       f"repos/{repo}/issues/{number}/events?per_page=100", repo=repo)
    event = next((event for page in reversed(events) for event in reversed(page)
                  if event["event"] in {"labeled", "unlabeled"}
                  and event.get("label", {}).get("name") == "hold"), {})
    adder = (event.get("actor") or {}).get("login") if event.get("event") == "labeled" else None
    report.update(adder=adder, hold_event=event.get("id"))
    kind, target = condition(pr.get("body"))
    if not kind:
        return dict(report, result="missing_or_invalid_condition",
                    proposal=("Hold-until: cheese <question link>" if adder == args.owner_login
                              else "Hold-until: <condition recorded by the adder>"))
    if not adder or (adder.casefold() == args.owner_login.casefold() and kind != "cheese"):
        return dict(report, result="owner_or_adder_unverified")

    proof = None
    review_needed = kind == "review-pass"
    ci_needed = False
    if kind == "merged" and target.casefold() != args.pr.casefold():
        other, n = target.split("#")
        dependency = read_json(gh, "api", f"repos/{other}/pulls/{n}", repo=other)
        if dependency.get("merged") and dependency.get("merge_commit_sha"):
            proof = {"dependency": dependency["html_url"], "merge_commit": dependency["merge_commit_sha"]}
    elif kind == "cheese":
        link = re.fullmatch(rf"{re.escape(args.board_url.rstrip('/'))}/issues/([A-Z]+-[1-9][0-9]*)#comment-({CARD})", target)
        if link:
            issue, card = link.groups()
            comments = read_json(board, "issue", "comment", "list", issue, "--thread", card,
                                 "--tail", "30", "--output", "json")
            accepted = card_proof(comments, card, args.owner_id, url, head)
            if accepted:
                proof = {"card": target, "answer": accepted[0]}
                review_needed = ci_needed = accepted[1]
    if review_needed:
        pages = read_json(gh, "api", "--paginate", "--slurp",
                          f"repos/{repo}/commits/{head}/statuses?per_page=100", repo=repo)
        # GitHub returns newest first, including when a newer status supersedes a PASS.
        latest = next((entry for page in pages for entry in page
                       if entry["context"] == "agent-review"), {})
        creator = latest.get("creator") or {}
        if (latest.get("state") != "success" or creator.get("login") != args.review_bot
                or creator.get("type") != "Bot"):
            return dict(report, result="waiting_review")
        proof = dict(proof or {}, review="agent-review")
    if ci_needed:
        checks = read_json(gh, "pr", "checks", number, "-R", repo, "--required",
                           "--json", "name,bucket", allowed=(0, 1, 8), repo=repo)
        required = [check for check in checks if check["name"] not in {"no-hold", "agent-review"}]
        if not required or any(check["bucket"] not in {"pass", "skipping"} for check in required):
            return dict(report, result="waiting_ci")
        proof["required_ci"] = [check["name"] for check in required]
    if not proof:
        return dict(report, result="waiting_condition")
    current = read_json(gh, "api", endpoint, repo=repo)
    fields = ("state", "body", "labels", "updated_at")
    if current["head"]["sha"] != head or any(current[key] != pr[key] for key in fields):
        return dict(report, result="pr_changed")
    return dict(report, result="condition_met_log_only", proof=proof)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("pr", help="owner/repo#number")
    parser.add_argument("--board-url", required=True, help="trusted workspace URL ending in its workspace slug")
    parser.add_argument("--owner-id", required=True, help="trusted workspace owner ID")
    parser.add_argument("--owner-login", required=True, help="trusted GitHub login of the workspace owner")
    parser.add_argument("--review-bot", required=True, help="trusted GitHub bot that publishes agent-review")
    args = parser.parse_args()
    if not re.fullmatch(PR, args.pr, flags=re.ASCII):
        parser.error("expected owner/repo#number")
    try:
        report = audit(args)
    except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError):
        print(json.dumps({"pr": args.pr, "result": "evidence_unavailable"}))
        return 2
    print(json.dumps(report))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
