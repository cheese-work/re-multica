import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { decideScopes, filters } from "./ci-scope.mjs";

const selected = Object.fromEntries(Object.keys(filters).map((k) => [k, "true"]));
test("push selection receives the last successful main SHA", () => {
  const workflow = readFileSync(new URL("../.github/workflows/ci.yml", import.meta.url), "utf8");
  assert.match(workflow, /PUSH_BASE_SHA: \$\{\{ steps.green.outputs.sha }}/);
});
test("main daemon-only diffs skip browser E2E, but mixed and unproven diffs keep it", () => {
  const daemon = ["server/internal/daemon/gc.go"];
  assert.equal(decideScopes("push", selected, daemon).e2e, "false");
  for (const files of [null, [], [...daemon, "server/internal/handler/issue.go"], [...daemon, "apps/web/app/page.tsx"]]) {
    assert.equal(decideScopes("push", selected, files).e2e, "true");
  }
  assert.equal(decideScopes("push", {}, daemon, true).e2e, "true");
  for (const event of ["schedule", "workflow_dispatch", "merge_group"]) {
    assert.equal(decideScopes(event, {}, daemon).e2e, "true");
  }
});

test("push CLI compares the last green tree, includes rename sources, and fails closed on missing history", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "e2e-push-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const gitEnv = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith("GIT_")));
  const git = (...args) => execFileSync("git", args, { cwd: dir, env: gitEnv, encoding: "utf8" }).trim();
  const put = (path, text) => {
    mkdirSync(join(dir, path, ".."), { recursive: true });
    writeFileSync(join(dir, path), text);
  };
  const commit = () => { git("add", "."); git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture"); return git("rev-parse", "HEAD"); };
  git("init", "-q");
  put("server/internal/handler/source.go", "original\n");
  const green = commit();
  put("server/internal/daemon/gc.go", "daemon\n");
  commit();
  const script = fileURLToPath(new URL("./ci-scope.mjs", import.meta.url));
  let count = 0;
  const run = (base) => {
    const output = join(dir, `output-${count++}`);
    const r = spawnSync(process.execPath, [script, "decide"], { cwd: dir, encoding: "utf8",
      env: { ...gitEnv, EVENT_NAME: "push", PUSH_BASE_SHA: base, FILTER_RESULTS: JSON.stringify(selected), GITHUB_OUTPUT: output } });
    assert.equal(r.status, 0, r.stderr);
    const result = /^e2e=(true|false)$/m.exec(readFileSync(output, "utf8"));
    return result[1];
  };
  assert.equal(run(green), "false");
  for (const base of ["", "0".repeat(40), "--help"]) assert.equal(run(base), "true");
  // Move a covered server source into an excluded directory. Both ends matter.
  git("mv", "server/internal/handler/source.go", "server/internal/daemon/source.go");
  const broken = commit();
  assert.equal(run(green), "true");
  put("server/internal/daemon/gc.go", "another daemon change\n");
  commit();
  assert.equal(run(broken), "false");
  assert.equal(run(green), "true", "a later daemon edit cannot erase the unvalidated server change");
  const beforeUnicodePath = git("rev-parse", "HEAD");
  put("server/internal/handler/é.go", "covered server path\n");
  commit();
  assert.equal(run(beforeUnicodePath), "true", "Git quoting must not hide a covered path");
});
