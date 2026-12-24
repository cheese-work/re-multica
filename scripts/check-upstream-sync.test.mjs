import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

import { checkSync } from "./check-upstream-sync.mjs";

const script = fileURLToPath(new URL("./check-upstream-sync.mjs", import.meta.url));

// A fork and an upstream that merge without a conflict and still break the fork.
function repo(t) {
  const cwd = mkdtempSync(join(tmpdir(), "upstream-sync-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const git = (...args) => execFileSync("git", ["-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false", ...args], { cwd, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();
  const commit = (message, files) => {
    for (const [file, text] of Object.entries(files)) {
      mkdirSync(dirname(join(cwd, file)), { recursive: true });
      writeFileSync(join(cwd, file), text);
    }
    git("add", "-A");
    git("commit", "-qm", message);
    return git("rev-parse", "HEAD");
  };
  return { cwd, git, commit };
}

const answer = (extra = "") => `package h\n\nfunc Answer() {\n\tq.CloseCard()\n${extra}}\n`;
const query = (name) => `-- name: ${name} :exec\nUPDATE comment SET\n  answered_at = now(),\n  updated_at = now()\nWHERE id = $1;\n`;

function sync(t) {
  const { cwd, git, commit } = repo(t);
  git("init", "-q", "-b", "main");
  const base = commit("base", {
    "server/sqlc.yaml": "schema: migrations/\n",
    "server/migrations/001_a.up.sql": "select 1;\n",
    "server/migrations/001_a.down.sql": "select 1;\n",
    "server/pkg/db/queries/card.sql": query("CloseCard"),
    "server/h/answer.go": answer(),
  });
  const fork = commit("feat: guard and release", {
    "FORK-FEATURES.md": "# Fork\n\n### S7 · Release the issue\n",
    "server/migrations/990001_f.up.sql": "select 1;\n",
    "server/migrations/990001_f.down.sql": "select 1;\n",
    "server/h/answer.go": answer("\trelease()\n"),
    "server/cmd/guard.go": 'package cmd\n\nfunc Guard() {\n\tlook("tool.cmd")\n}\n',
  });
  git("switch", "-qc", "upstream", base);
  const upstream = commit("upstream", {
    "server/sqlc.yaml": 'schema:\n  - "migrations/[0-9][0-9][0-9]_*.up.sql"\n',
    "server/pkg/db/queries/dismiss.sql": query("DismissCard"),
    "server/h/dismiss.go": "package h\n\nfunc Dismiss() {\n\tq.DismissCard()\n}\n",
    "server/cmd/relay.go": 'package cmd\n\nfunc Relay() {\n\tlook("tool.cmd")\n}\n\nfunc Other() {\n\tlook("unrelated")\n}\n',
  });
  git("switch", "-q", "main");
  git("merge", "-q", "--no-ff", "--no-edit", upstream);
  return { cwd, git, commit, fork, upstream };
}

test("lists the three kinds of silent break and nothing else", (t) => {
  const { cwd, fork, upstream } = sync(t);
  const items = checkSync({ fork, upstream, head: "HEAD", cwd });
  assert.deepEqual(items.map(({ file, line, signal }) => [file, line, signal]), [
    ["server/sqlc.yaml", 1, "pattern"],
    ["server/h/dismiss.go", 3, "column"],
    ["server/cmd/relay.go", 3, "name"],
  ]);
  for (const { feature } of items) assert.equal(feature, "S7 (feat: guard and release)");
  // The down migration was left out on purpose, so only the up file is missed.
  assert.match(items[0].check, /skip 1 file.*990001_f\.up\.sql/);
  assert.match(items[1].check, /Dismiss:3 writes comment\.answered_at, like the fork's Answer /);
  assert.match(items[2].check, /Relay:3 uses tool\.cmd, like the fork's Guard /);
});

test("an item goes away once the code is adapted", (t) => {
  const { cwd, commit, fork, upstream } = sync(t);
  commit("fix: adapt", {
    "server/sqlc.yaml": 'schema:\n  - "migrations/[0-9][0-9][0-9]_*.up.sql"\n  - "migrations/99[0-9][0-9][0-9][0-9]_*.up.sql"\n',
    "server/h/dismiss.go": "package h\n\nfunc Dismiss() {\n\tq.DismissCard()\n\trelease()\n}\n",
    "server/cmd/relay.go": 'package cmd\n\nfunc Relay() {\n\tGuard()\n\tlook("tool.cmd")\n}\n',
  });
  assert.deepEqual(checkSync({ fork, upstream, head: "HEAD", cwd }), []);
});

test("finds an upstream merge in a range and ignores merges of the fork itself", (t) => {
  const { cwd, git, commit, fork } = sync(t);
  const cli = (...args) => execFileSync(process.execPath, [script, ...args], { cwd, encoding: "utf8", env: { ...process.env, GITHUB_STEP_SUMMARY: "" } });
  assert.match(cli("--base", fork), /Upstream sync check[\s\S]*\n3\. /);
  assert.equal(cli("--base", fork, "--find"), "sync=true\n");

  const merged = git("rev-parse", "HEAD");
  git("switch", "-qc", "feature");
  commit("feature", { "a.txt": "a\n" });
  git("switch", "-q", "main");
  git("merge", "-q", "--no-ff", "--no-edit", "feature");
  assert.equal(cli("--base", merged, "--find"), "sync=false\n");
  assert.equal(cli("--base", merged), "No upstream merge in this range.\n");
});
