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
