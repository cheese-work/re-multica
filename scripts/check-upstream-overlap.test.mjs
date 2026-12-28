import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

import { findOverlaps, multicaClient, plannedEntries, postReports } from "./check-upstream-overlap.mjs";

// The real case: upstream shipped "Needs me" (#13519) while the fork built a
// "Needs you" tab (re-multica #194) without comparing the two.
const upstream13519 = {
  sha: "ade0b0195d1e7486a427522e20ac5a6fab1c8c3b",
  subject: "feat(inbox): add Needs me and Working sections under multica_v1 (MUL-11929) (#13519)",
  files: [
    "packages/core/navigation/v1-sidebar-store.ts",
    "packages/views/inbox/components/inbox-list.tsx",
    "packages/views/inbox/components/inbox-page.tsx",
    "packages/views/inbox/components/inbox-tabs.tsx",
    "packages/views/layout/v1-sidebar.tsx",
    "packages/views/locales/en/inbox.json",
  ],
};
const unrelated = {
  sha: "1111111111111111111111111111111111111111",
  subject: "fix(daemon): retry a runtime heartbeat after sleep (#13600)",
  files: ["server/internal/daemon/heartbeat.go", "packages/views/locales/en/inbox.json"],
};
const rc605 = {
  id: "PR#194",
  issue: "RC-605",
  title: "feat(inbox): Needs you lens in the Inbox (RC-605) [squash]",
  files: [
    "packages/core/api/client.ts",
    "packages/views/inbox/components/inbox-page.tsx",
    "packages/views/inbox/components/inbox-tabs.tsx",
    "packages/views/locales/en/inbox.json",
  ],
};
const planned = { id: "comment-quiet-window", issue: "RC-1", title: "Wait for a comment burst to end before starting its run", files: [] };
// What the last 500 upstream commits make hot and common.
const hot = new Set(["packages/core/api/client.ts"]);
const common = new Set(["inbox"]);

test("reports the RC-605 overlap with upstream #13519 and nothing for an unrelated commit", () => {
  const found = findOverlaps([upstream13519, unrelated], [rc605, planned], { hot, common });
  assert.deepEqual(found.map((o) => [o.target.id, o.commit.sha]), [["PR#194", upstream13519.sha]]);
  assert.deepEqual(found[0].paths, [
    "packages/views/inbox/components/inbox-page.tsx",
    "packages/views/inbox/components/inbox-tabs.tsx",
  ]);
  assert.ok(found[0].words.includes("inbox"));
  assert.deepEqual(findOverlaps([unrelated], [rc605, planned], { hot, common }), []);
});

test("a planned entry without paths matches on title words alone", () => {
  const debounce = { sha: "2".repeat(40), subject: "feat(server): debounce a comment burst before starting the run", files: ["server/a.go"] };
  assert.deepEqual(findOverlaps([debounce], [planned], { hot, common }).map((o) => o.target.id), ["comment-quiet-window"]);
});

test("shared hot files, tests, locales and everyday words are not an overlap", () => {
  const busy = {
    sha: "3".repeat(40),
    subject: "fix(agents): show the run error",
    files: ["packages/core/api/client.ts", "packages/views/inbox/components/inbox-page.test.tsx", "packages/views/locales/en/inbox.json"],
  };
  const target = { id: "PR#1", issue: "RC-2", title: "feat(agents): show the run timeline", files: busy.files };
  assert.deepEqual(findOverlaps([busy], [target], { hot, common }), []);
});

test("each overlap is posted once, on the matching issue", () => {
  const overlaps = findOverlaps([upstream13519], [rc605], { hot, common });
  const comments = [];
  const multica = {
    read: () => comments.join("\n"),
    post: (issue, body) => comments.push(`${issue}\n${body}`),
  };
  const options = { repo: "cheese-work/re-multica", upstreamRepo: "multica-ai/multica" };
  assert.equal(postReports(overlaps, multica, options), 1);
  assert.match(comments[0], /^RC-605\n/);
  assert.match(comments[0], /https:\/\/github\.com\/multica-ai\/multica\/commit\/ade0b019/);
  assert.equal(postReports(overlaps, multica, options), 0);
  assert.equal(postReports([], multica, options), 0);
});

// Stands in for the real CLI, which refuses a content file outside the working
// directory unless told otherwise.
const STUB = `#!/usr/bin/env node
const { appendFileSync, readFileSync } = require("node:fs");
const { resolve, sep } = require("node:path");
const args = process.argv.slice(2);
const file = args[args.indexOf("--content-file") + 1];
if (args[2] === "list") process.stdout.write("[]");
else if (!resolve(file).startsWith(process.cwd() + sep) && !args.includes("--allow-external-file")) process.exit(1);
else appendFileSync(process.env.STUB_LOG, args[3] + " " + readFileSync(file, "utf8"));
`;

test("the real client can post its comment through the CLI", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "multica-stub-"));
  const saved = { ...process.env };
  t.after(() => {
    process.env = saved;
    rmSync(dir, { recursive: true, force: true });
  });
  writeFileSync(join(dir, "multica"), STUB);
  chmodSync(join(dir, "multica"), 0o755);
  Object.assign(process.env, { MULTICA_CLI_PATH: join(dir, "multica"), STUB_LOG: join(dir, "log") });
  const multica = multicaClient();
  assert.equal(multica.read("RC-605"), "[]");
  multica.post("RC-605", "body");
  assert.equal(readFileSync(join(dir, "log"), "utf8"), "RC-605 body");
});

test("one failed read or post does not stop the later reports", () => {
  const overlaps = ["RC-1", "RC-2", "RC-3"].map((issue) => ({ target: { ...rc605, issue }, commit: upstream13519, paths: [], words: [] }));
  const posted = [];
  const multica = {
    read: (issue) => {
      if (issue === "RC-1") throw new Error("no such issue");
      return "";
    },
    post: (issue) => {
      if (issue === "RC-2") throw new Error("refused");
      posted.push(issue);
    },
  };
  const options = { repo: "a/b", upstreamRepo: "c/d" };
  assert.throws(() => postReports(overlaps, multica, options), /posted 1.*RC-1: no such issue.*RC-2: refused/s);
  assert.deepEqual(posted, ["RC-3"]);
});

test("a planned entry belongs to the issue of the commit that added it", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "entries-"));
  const cwd = process.cwd();
  t.after(() => {
    process.chdir(cwd);
    rmSync(dir, { recursive: true, force: true });
  });
  process.chdir(dir);
  const git = (...args) => execFileSync("git", ["-c", "user.name=t", "-c", "user.email=t@t", ...args]);
  const commit = (body, message) => {
    writeFileSync("fork-features/quiet.md", body);
    git("add", "-A");
    git("commit", "-qm", message);
  };
  git("init", "-q");
  mkdirSync("fork-features");
  commit("### quiet · Wait\n- **Status:** planned\n", "feat: add (RC-354)");
  commit("### quiet · Wait\n- **Status:** planned\nwording\n", "docs: reword (RC-669)");
  assert.deepEqual(plannedEntries("fork-features").map((e) => e.issue), ["RC-354"]);
});
