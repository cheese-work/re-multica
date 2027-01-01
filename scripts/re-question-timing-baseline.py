"""Summarize session answers on issues discoverable in the authenticated owner's inbox."""

import argparse
from datetime import datetime, timedelta, timezone
import json
import os
import statistics
import subprocess
from zoneinfo import ZoneInfo


def cli(*args):
    result = subprocess.run(
        [os.environ["MULTICA_CLI_PATH"], *args, "--output", "json"],
        check=True, stdout=subprocess.PIPE, text=True,
    )
    return json.loads(result.stdout)


def summarize(member, since, zone):
    issues = set()
    # Archived inbox rows represent whole issues, and an active row can
    # hide an issue from the archive. Use both views only to find issues.
    for flags in ([], ["--archived"]):
        for item in cli("inbox", "list", "--since", since.isoformat(), *flags):
            if item.get("issue_id"):
                issues.add(item["issue_id"])

    measured = []
    cards = 0
    missing = 0
    for issue in sorted(issues):
        comments = {
            c["id"]: c for c in cli("issue", "comment", "list", issue,
                                    "--since", since.isoformat())
        }
        for card in comments.values():
            if not card.get("question"):
                continue
            cards += 1
            answer_id = card.get("question_answer_comment_id")
            if not answer_id:
                continue
            answer = comments.get(answer_id)
            if not answer:
                missing += 1
                continue
            if (answer.get("author_type"), answer.get("author_id"), answer.get("actor_source")) != (
                "member", member, "session"
            ):
                continue
            asked = datetime.fromisoformat(card["created_at"]).astimezone(zone)
            answered = datetime.fromisoformat(card["question_answered_at"])
            kinds = tuple(q["type"] for q in card["question"]["questions"])
            measured.append((asked, answered, asked.hour, asked.weekday(), kinds))

    delays = [(answered - asked).total_seconds() for asked, answered, *_ in measured]
    return {
        "inbox_issues": len(issues),
        "question_comments": cards,
        "missing_answer_comments": missing,
        "sample_size": len(measured),
        "distinct_ask_days": len({asked.date() for asked, *_ in measured}),
        "median_answer_seconds": statistics.median(delays) if delays else None,
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("member", help="UUID of the authenticated inbox owner")
    parser.add_argument("--days", type=int, default=30)
    parser.add_argument("--timezone", type=ZoneInfo, default=ZoneInfo("Asia/Ho_Chi_Minh"))
    args = parser.parse_args()
    if args.days < 1:
        parser.error("--days must be positive")
    since = datetime.now(timezone.utc).replace(microsecond=0) - timedelta(days=args.days)
    print(json.dumps(summarize(args.member, since, args.timezone)))
