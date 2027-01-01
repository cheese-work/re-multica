import { spawnSync } from "node:child_process";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

test("hold audit identifies release evidence and rejects unsafe inputs", () => {
  const result = spawnSync("python3", ["-B", "-"], {
    cwd: new URL("..", import.meta.url),
    input: `
import runpy
namespace = runpy.run_path("scripts/hold-release.py")
condition = namespace["condition"]
card_proof = namespace["card_proof"]
assert condition("Hold-until: review-pass") == ("review-pass", None)
assert condition("Hold-until: merged org/repo#2") == ("merged", "org/repo#2")
assert condition("Hold-until: review-pass\\nHold-until: review-pass") == (None, None)
assert condition("Hold-until: merged org/repo#2; cat test") == (None, None)
assert condition("\`\`\`\\nHold-until: review-pass\\n\`\`\`") == (None, None)
url = "https://github.com/org/repo/pull/1"
head = "a" * 40
cards = [{
    "id": "q", "question_answer_comment_id": "a", "question": {
        "text": f"Hold-release-for: {url}@{head}",
        "questions": [{"id": "hold", "options": [
            {"id": "release-after-review-ci", "label": "Gỡ hold khi review PASS và CI xanh"},
            {"id": "keep", "label": "Giữ hold"}
        ]}]
    }
}, {
    "id": "a", "parent_id": "q", "author_id": "owner", "author_type": "member",
    "actor_source": "session", "question_answer": {
        "question_comment_id": "q",
        "answers": [{"question_id": "hold", "option_ids": ["release-after-review-ci"]}]
    }
}]
assert card_proof(cards, "q", "owner", url, head) == ("a", True)
assert card_proof(cards, "q", "owner", url, "b" * 40) is None
assert card_proof(cards, "q", "someone-else", url, head) is None
for origin in ("mcp", "token", None):
    cards[1]["actor_source"] = origin
    assert card_proof(cards, "q", "owner", url, head) is None
cards[1]["actor_source"] = "session"
cards[1]["question_answer"]["note"] = "Wait for another decision."
assert card_proof(cards, "q", "owner", url, head) is None
`,
    encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
});

test("no-hold check explains the live hold and keeps failing until it is gone", () => {
  const workflow = readFileSync(new URL("../.github/workflows/no-hold.yml", import.meta.url), "utf8");
  const script = workflow.split("        run: |\n")[1].trimEnd()
    .split("\n").map((line) => line.slice(10)).join("\n");
  const mock = `
gh() {
  case "$*" in
    *issues*) printf '%s\\n' '[[{"event":"labeled","label":{"name":"hold"},"actor":{"login":"the-adder"}}]]' ;;
    *) printf '%s\\n' "$PR_JSON" ;;
  esac
}
`;
  function check(labels, body) {
    return spawnSync("bash", ["-c", mock + script], {
      encoding: "utf8",
      env: {
        ...process.env,
        GITHUB_REPOSITORY: "example/repo",
        PR_NUMBER: "1",
        PR_JSON: JSON.stringify({ labels, body }),
      },
    });
  }
  const labels = [{ name: "hold" }];
  const missing = check(labels, "");
  assert.equal(missing.status, 1, missing.stderr);
  assert.match(missing.stdout, /Hold adder "the-adder"/);
  const declared = check(labels, "Hold-until: review-pass");
  assert.equal(declared.status, 1, declared.stderr);
  assert.match(declared.stdout, /Declared release condition "Hold-until: review-pass"/);
  const released = check([], "Hold-until: review-pass");
  assert.equal(released.status, 0, released.stderr);
});

test("hold audit reads the newest commit status from the trusted app", () => {
  const result = spawnSync("python3", ["-B", "-"], {
    cwd: new URL("..", import.meta.url),
    encoding: "utf8",
    input: `
import os
import runpy
from types import SimpleNamespace
from unittest.mock import patch

audit = runpy.run_path("scripts/hold-release.py")["audit"]
head = "a" * 40
pr = {"state": "open", "head": {"sha": head}, "body": "Hold-until: review-pass",
      "labels": [{"name": "hold"}], "updated_at": "2026-01-01T00:00:00Z"}
event = {"event": "labeled", "id": 1, "label": {"name": "hold"}, "actor": {"login": "adder"}}
passed = {"context": "agent-review", "state": "success", "target_url": None,
          "creator": {"login": "review-app[bot]", "type": "Bot"}}
pending = dict(passed, state="pending")
spoofed = dict(passed, creator={"login": "another-app[bot]", "type": "Bot"})
args = SimpleNamespace(pr="org/repo#1", owner_login="owner", review_bot="review-app[bot]")

for statuses, expected in (
    ([{"context": "other-check", "state": "pending"}, passed], "condition_met_log_only"),
    ([pending, passed], "waiting_review"),
    ([spoofed, passed], "waiting_review"),
    ([], "waiting_review"),
):
    def read_json(command, *flags, **kwargs):
        endpoint = flags[-1]
        if endpoint == "repos/org/repo/pulls/1":
            return pr
        if endpoint.startswith("repos/org/repo/issues/1/events"):
            return [[event]]
        if endpoint == f"repos/org/repo/commits/{head}/status":
            return {"sha": head, "statuses": [
                {key: value for key, value in status.items() if key != "creator"} for status in statuses
            ]}
        assert endpoint == f"repos/org/repo/commits/{head}/statuses?per_page=100", endpoint
        assert "--paginate" in flags and "--slurp" in flags
        return [[status] for status in statuses]

    with patch.dict(os.environ, MULTICA_GH_PATH="unused", MULTICA_CLI_PATH="unused"), \\
         patch.dict(audit.__globals__, read_json=read_json):
        report = audit(args)
    assert report["result"] == expected, report
`,
  });
  assert.equal(result.status, 0, result.stderr);
});
