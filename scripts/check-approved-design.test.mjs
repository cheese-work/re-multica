import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { missingVisualEvidence } from "./check-approved-design.mjs";

const repo = "cheese-work/re-multica";
const overview = "packages/views/projects/components/project-resources-section.tsx";
const design = "[Overview](https://github.com/cheese-work/re-multica/blob/main/design/rc-27/approved/kZGjqfuD2w.html)";
const photo = "![Running app](https://github.com/user-attachments/assets/12345678-abcd-1234-abcd-123456789012)";

test("requires both kinds of evidence for the affected screen", () => {
  assert.equal(missingVisualEvidence([overview], design, repo).length, 1);
  assert.equal(missingVisualEvidence([overview], photo, repo).length, 1);
  assert.deepEqual(missingVisualEvidence([overview], design + "\n" + photo, repo), []);
});

test("rejects commented evidence and unapproved or missing frames", () => {
  assert.equal(missingVisualEvidence([overview], design + "\n<!-- " + photo + " -->", repo).length, 1);
  assert.equal(missingVisualEvidence([overview], photo + "\n" + design.replace("kZGjqfuD2w", "missing"), repo).length, 1);
  assert.equal(missingVisualEvidence([overview], photo + "\n" + design.replace("/approved/", "/draft/"), repo).length, 1);
});

test("ignores code outside the mapped screen and its tests", () => {
  assert.deepEqual(missingVisualEvidence(["server/cmd/server/main.go"], "", repo), []);
  assert.deepEqual(missingVisualEvidence([overview.replace(".tsx", ".test.tsx")], "", repo), []);
});

test("accepts commit-pinned images from this repository", () => {
  const base = "https://raw.githubusercontent.com/cheese-work/re-multica/";
  const commit = "7f2bcd6c08410d45c84f3a7f7bce0bc8fd1a37d4";
  const path = "/rc-1525/overview.png";
  const evidence = (url) => design + "\n![Running app](" + url + ")";

  assert.deepEqual(missingVisualEvidence([overview], evidence(base + commit + path), repo), []);
  assert.equal(missingVisualEvidence([overview], evidence(base + "main" + path), repo).length, 1);
  assert.equal(missingVisualEvidence([overview], evidence(base.replace("cheese-work", "other") + commit + path), repo).length, 1);
  assert.equal(missingVisualEvidence([overview], evidence(base + commit + "/README.md"), repo).length, 1);
});

test("checks only the PR changes in a depth-2 merge checkout after the base advances", (t) => {
  const scratch = mkdtempSync(join(tmpdir(), "approved-design-"));
  t.after(() => rmSync(scratch, { recursive: true, force: true }));
  const source = join(scratch, "source");
  const checkout = join(scratch, "checkout");
  mkdirSync(source);
  const git = (...args) => execFileSync("git", [
    "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
    "-c", "commit.gpgsign=false", ...args,
  ], { cwd: source, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();

  git("init", "-b", "main");
  git("commit", "--allow-empty", "-m", "Original base");
  const originalBase = git("rev-parse", "HEAD");
  git("switch", "-c", "pr");
  writeFileSync(join(source, "server-change.txt"), "PR-only change");
  git("add", ".");
  git("commit", "-m", "Change outside the approved screens");

  git("switch", "main");
  mkdirSync(dirname(join(source, overview)), { recursive: true });
  writeFileSync(join(source, overview), "// Change on main only");
  git("add", ".");
  git("commit", "-m", "Advance main with a screen change");
  git("merge", "--no-ff", "pr", "-m", "Simulate GitHub merge ref");
  git("clone", "--no-local", "--depth=2", source, checkout);

  const script = fileURLToPath(new URL("./check-approved-design.mjs", import.meta.url));
  assert.doesNotThrow(() => execFileSync(process.execPath, [script], {
    cwd: checkout,
    env: { ...process.env, BASE_SHA: originalBase, REPOSITORY: repo, PR_BODY: "" },
    stdio: ["ignore", "pipe", "pipe"],
  }));
});
