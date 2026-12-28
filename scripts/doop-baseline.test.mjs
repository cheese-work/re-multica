import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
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
});
