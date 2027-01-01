import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

test("counts every session answer even when the archive hides an active issue", (t) => {
  const directory = mkdtempSync(join(tmpdir(), "question-baseline-"));
  t.after(() => rmSync(directory, { recursive: true, force: true }));
  const cli = join(directory, "multica");
  writeFileSync(cli, `#!/usr/bin/env python3
import json
import sys

args = sys.argv[1:]
if args[:2] == ["inbox", "list"]:
    # The active row hides the issue from the grouped archive. A type
    # filter also drops the active row, which is an ordinary notification.
    rows = [] if "--archived" in args or "--type" in args else [
        {"issue_id": "issue", "type": "mentioned", "comment_id": "unrelated"}
    ]
elif args[:4] == ["issue", "comment", "list", "issue"]:
    rows = []
    for i, (author, source) in enumerate([
        ("owner", "session"), ("owner", "session"), ("owner", "token"),
        ("owner", "mcp"), ("other", "session"), ("owner", None),
    ], start=1):
        asked = f"2026-12-{i:02d}T08:00:00Z"
        answered = f"2026-12-{i:02d}T08:{i:02d}:00Z"
        rows.extend([
            {"id": f"q{i}", "created_at": asked,
             "question": {"questions": [{"type": "single"}]},
             "question_answer_comment_id": f"a{i}", "question_answered_at": answered},
            {"id": f"a{i}", "author_type": "member", "author_id": author, "actor_source": source},
        ])
else:
    sys.exit("unexpected fixture command")
print(json.dumps(rows))
`, { mode: 0o755 });

  const script = fileURLToPath(new URL("./re-question-timing-baseline.py", import.meta.url));
  const output = execFileSync("python3", [script, "owner"], {
    encoding: "utf8",
    env: { ...process.env, MULTICA_CLI_PATH: cli },
  });
  const result = JSON.parse(output);
  assert.equal(result.sample_size, 2);
  assert.equal(result.distinct_ask_days, 2);
  assert.equal(result.median_answer_seconds, 90);
});
