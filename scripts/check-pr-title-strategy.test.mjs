import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

import { evaluateTitleStrategy } from "./check-pr-title-strategy.mjs";

const script = fileURLToPath(new URL("./check-pr-title-strategy.mjs", import.meta.url));

const codes = (title) => evaluateTitleStrategy(title).errors.map((e) => e.code);
const cli = (args) => spawnSync(process.execPath, [script, ...args], { encoding: "utf8", env: { ...process.env, GITHUB_STEP_SUMMARY: "" } });

test("titles this repo already merges pass with the strategy they name", () => {
  for (const [title, strategy] of [
    ["feat(github): request optional workflows:write on managed agent tokens (RC-192) [squash]", "squash"],
    ["sync upstream v0.17.0 into re-multica main (RC-175) [merge]", "merge"],
    ["[squash] fix(ghsnapshot): heal missed PR webhooks from the snapshot read (RC-78)", "squash"],
    ["[merge] chore: fold the release branch", "merge"],
  ]) {
    assert.deepEqual(evaluateTitleStrategy(title), { ok: true, strategy, errors: [] }, title);
  }
});

test("a title without a marker fails", () => {
  for (const title of [
    "feat(tooling): check rule document budgets, edit frequency and product time (RC-165)",
    "docs(fork): add FORK-FEATURES ledger with retirement tests (RC-85)",
    "fix: merge conflict banner overlaps the squash toggle",
  ]) {
    assert.deepEqual(codes(title), ["missing-strategy"], title);
  }
});

test("two markers are duplicate or conflicting, never a pass", () => {
  assert.deepEqual(codes("[squash] feat: x [squash]"), ["duplicate-strategy"]);
  assert.deepEqual(codes("[squash] feat: x [merge]"), ["conflicting-strategy"]);
  assert.deepEqual(codes("feat: x [merge] [squash]"), ["conflicting-strategy"]);
});

test("a marker in the middle of the title is misplaced", () => {
  assert.deepEqual(codes("feat: x [squash] for RC-1"), ["strategy-misplaced"]);
});

test("look-alike markers are malformed, even beside a valid one", () => {
  for (const title of [
    "feat: x [Squash]",
    "feat: x [ squash ]",
    "feat: x [squash-merge]",
    "feat: x [rebase]",
    "feat: x [[squash]]",
    "[merge]/[merge] feat: x",
    "feat: x squash]",
    "feat: x [merge",
    "feat: x[squash]",
    "feat: x [squash]!",
  ]) {
    assert.ok(codes(title).includes("malformed-strategy"), `${title} -> ${codes(title)}`);
  }
  assert.deepEqual(codes("feat: x [Merge] [squash]"), ["malformed-strategy"]);
  assert.deepEqual(codes("fix [squash_merge] [merge]"), ["malformed-strategy"]);
  assert.deepEqual(codes("fix [squash-merge] [merge]"), ["malformed-strategy"]);
});

test("a marker inside an unmatched bracket is malformed", () => {
  for (const title of ["fix [ [merge]", "[squash] ] fix", "fix ( [merge] ]"]) {
    assert.ok(codes(title).includes("malformed-strategy"), `${title} -> ${codes(title)}`);
  }
  assert.equal(evaluateTitleStrategy("[WIP] fix [a] b [merge]").ok, true);
});

test("unusable titles fail closed", () => {
  for (const title of [undefined, null, 42, "", "   ", "feat: x\n[squash]", "feat: x\u0000 [squash]"]) {
    assert.deepEqual(codes(title), ["invalid-title"], JSON.stringify(title));
  }
});

test("CLI exits 0 pass, 1 rejected title, 2 unusable input", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "pr-title-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const file = (name, body) => {
    writeFileSync(join(dir, name), body);
    return join(dir, name);
  };

  const pass = cli(["--pr", file("ok.json", JSON.stringify({ title: "feat: x (RC-1) [squash]" }))]);
  assert.equal(pass.status, 0, pass.stderr);
  assert.match(pass.stdout, /PASS \(squash\)/);

  const fail = cli(["--title", "feat: x (RC-1)"]);
  assert.equal(fail.status, 1);
  assert.match(fail.stdout, /ERROR \[missing-strategy\]/);

  for (const args of [
    [],
    ["--bogus", "x"],
    ["--title"],
    ["--title", "a [squash]", "--pr", "x.json"],
    ["--title", "fix", "--title", "fix [squash]"],
    ["--pr", join(dir, "absent.json"), "--pr", file("ok2.json", JSON.stringify({ title: "a [squash]" }))],
    ["--pr", join(dir, "absent.json")],
    ["--pr", file("bad.json", "{not json")],
    ["--pr", file("array.json", "[]")],
    ["--pr", file("notitle.json", JSON.stringify({ title: 7 }))],
  ]) {
    assert.equal(cli(args).status, 2, JSON.stringify(args));
  }
});
