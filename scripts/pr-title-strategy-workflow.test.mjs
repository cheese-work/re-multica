import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { chmodSync, copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

const script = fileURLToPath(new URL("./check-pr-title-strategy.mjs", import.meta.url));
const workflowPath = fileURLToPath(new URL("../.github/workflows/pr-title-strategy.yml", import.meta.url));
const SCRIPT_REL = "scripts/check-pr-title-strategy.mjs";

// The workflow runs the way GitHub runs it: its own `run:` text, a stub `gh`
// answering with the live title, and a real git remote whose base commit may
// hold the checker.
const workflow = readFileSync(workflowPath, "utf8");
const stepRun = (/- name: Check PR title merge strategy\n[\s\S]*? {8}run: \|\n([\s\S]*?)(?=\n {6}- |\n*$)/.exec(workflow)?.[1] ?? "")
  .replace(/^ {10}/gm, "");

test("workflow runs on every event that can change the title and reads it as data", () => {
  assert.match(workflow, /pull_request:\n {4}types: \[opened, edited, synchronize, reopened\]\n/);
  assert.match(workflow, /permissions:\n {2}contents: read\n {2}pull-requests: read\n/);
  assert.doesNotMatch(workflow, /pull_request_target/);
  assert.doesNotMatch(workflow, /\$\{\{[^}]*title/);
  assert.match(stepRun, /^set -euo pipefail$/m);
});

function replay(t, { liveTitle, baseHasChecker = true, ghFails = false, baseSha }) {
  const dir = mkdtempSync(join(tmpdir(), "pr-title-wf-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const git = (cwd, ...args) => execFileSync("git", ["-c", "user.name=t", "-c", "user.email=t@t", ...args], { cwd, encoding: "utf8" });
  const origin = join(dir, "origin");
  mkdirSync(join(origin, "scripts"), { recursive: true });
  git(origin, "init", "-q");
  if (baseHasChecker) copyFileSync(script, join(origin, SCRIPT_REL));
  writeFileSync(join(origin, "README"), "base");
  git(origin, "add", "-A");
  git(origin, "commit", "-qm", "base");
  const sha = baseSha ?? git(origin, "rev-parse", "HEAD").trim();
  const work = join(dir, "work");
  git(dir, "clone", "-q", origin, work);
  // The PR's own copy always passes, so a verdict shows which copy ran.
  mkdirSync(join(work, "scripts"), { recursive: true });
  writeFileSync(join(work, SCRIPT_REL), "console.log('head copy');\n");
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(dir, "live.json"), JSON.stringify({ title: liveTitle }));
  writeFileSync(join(bin, "gh"), ghFails ? "#!/bin/sh\nexit 1\n" : `#!/bin/sh\ncat '${join(dir, "live.json")}'\n`);
  chmodSync(join(bin, "gh"), 0o755);
  const runner = join(dir, "runner");
  mkdirSync(runner);
  const res = spawnSync("bash", ["-c", stepRun], {
    cwd: work,
    encoding: "utf8",
    env: {
      ...process.env,
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      RUNNER_TEMP: runner,
      GITHUB_STEP_SUMMARY: join(runner, "summary.md"),
      GH_TOKEN: "x",
      REPO: "cheese-work/re-multica",
      PR_NUMBER: "1",
      BASE_SHA: sha,
    },
  });
  let summary = "";
  try {
    summary = readFileSync(join(runner, "summary.md"), "utf8");
  } catch {}
  return { ...res, summary };
}

test("workflow judges the live title with the base commit's checker", (t) => {
  const red = replay(t, { liveTitle: "feat: x (RC-1)" });
  assert.equal(red.status, 1, red.stderr);
  assert.match(red.stdout, /missing-strategy/);
  assert.doesNotMatch(red.stdout, /head copy/);

  const green = replay(t, { liveTitle: "feat: x (RC-1) [merge]" });
  assert.equal(green.status, 0, green.stderr);
  assert.match(green.summary, /PASS \(merge\)/);
});

test("workflow uses the PR's checker only while the base has none, and says so", (t) => {
  const res = replay(t, { liveTitle: "anything", baseHasChecker: false });
  assert.equal(res.status, 0, res.stderr);
  assert.match(res.stdout, /head copy/);
  assert.match(res.summary, /base .* has no checker yet/);
});

test("workflow fails closed when the title or the base cannot be read", (t) => {
  assert.notEqual(replay(t, { liveTitle: "feat: x [squash]", ghFails: true }).status, 0);
  assert.notEqual(replay(t, { liveTitle: "feat: x [squash]", baseSha: "0".repeat(40) }).status, 0);
});
