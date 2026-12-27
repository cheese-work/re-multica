import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { check } from "./doop-baseline.mjs";

test("reports shipped UI changes the Baseline does not show", (t) => {
  const cwd = mkdtempSync(join(tmpdir(), "doop-baseline-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const git = (...args) => execFileSync("git", ["-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", ...args], { cwd, encoding: "utf8" }).trim();
  const commit = (path, subject) => {
    mkdirSync(join(cwd, dirname(path)), { recursive: true });
    writeFileSync(join(cwd, path), subject);
    git("add", "-A");
    git("commit", "-qm", subject);
    return git("rev-parse", "HEAD");
  };
  git("init", "-q");
  const recorded = commit("apps/web/page.tsx", "first screen");
  const server = commit("server/main.go", "server only");
  const tested = commit("packages/views/a.test.tsx", "test only");
  const ui = commit("packages/views/a.tsx", "new button");

  assert.equal(check(server, recorded, cwd).ok, true);
  assert.equal(check(tested, recorded, cwd).ok, true);

  const stale = check(ui, recorded, cwd);
  assert.equal(stale.ok, false);
  assert.match(stale.report, /missing from Baseline \(1\):\n- \w+ new button/);
  assert.equal(check(ui, ui, cwd).ok, true, "passes once the record moves");

  const rolledBack = check(recorded, ui, cwd);
  assert.equal(rolledBack.ok, false);
  assert.match(rolledBack.report, /not deployed \(1\)[\s\S]*--force-with-lease/);

  assert.equal(stale.title, "Doop Baseline is behind");
  assert.equal(check(ui, "origin/doop-baseline", cwd).title, "Doop Baseline branch is missing");
  assert.match(check(ui, "origin/doop-baseline", cwd).report, /No Baseline is recorded/);
  assert.match(check("", recorded, cwd).report, /not in this checkout/);

  const summary = join(cwd, "summary.md");
  const run = (to) => spawnSync(process.execPath, [new URL("./doop-baseline.mjs", import.meta.url).pathname, to, recorded], {
    cwd, encoding: "utf8", env: { ...process.env, BASELINE_CREATE_CHORE: "true", MULTICA_CLI_PATH: "/missing-service-cli",
      GITHUB_STEP_SUMMARY: summary, GITHUB_SERVER_URL: "https://github.com", GITHUB_REPOSITORY: "cheese-work/re-multica", GITHUB_RUN_ID: "1" },
  });
  assert.equal(run(ui).status, 1, "creation failure never hides the stale result");
  assert.match(readFileSync(summary, "utf8"), /FAILED to create\/update Baseline chore/);
  assert.equal(run(tested).status, 0, "up-to-date UI does not require service access");
});
