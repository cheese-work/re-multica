import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

// Exercise the actual PR runners with tool shims: unrelated diffs must still
// select the enabled guards without running the expensive test suites here.
test("PR filters retain enabled performance guards for unrelated changes", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "perf-ci-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const log = join(dir, "calls.jsonl");
  for (const tool of ["git", "pnpm", "go"]) {
    const path = join(dir, tool);
    writeFileSync(path, `#!${process.execPath}
const fs = require("node:fs");
if (${JSON.stringify(tool)} === "git") console.log(process.env.PERF_CHANGED_FILE);
else fs.appendFileSync(process.env.PERF_CALL_LOG, JSON.stringify(process.argv.slice(2)) + String.fromCharCode(10));
`);
    chmodSync(path, 0o755);
  }
  const env = { ...process.env, PATH: `${dir}:${process.env.PATH}`, PERF_CALL_LOG: log, MULTICA_PERF_GUARD: "1" };
  const run = (script, args, extra = {}) => {
    writeFileSync(log, "");
    const result = spawnSync(process.execPath, [script, ...args], { env: { ...env, ...extra }, encoding: "utf8" });
    assert.equal(result.status, 0, result.stderr + result.stdout);
    return readFileSync(log, "utf8");
  };
  for (const file of ["packages/views/issues/components/board-column.tsx", "packages/core/search-index/client.test.ts"]) {
    const calls = run("scripts/run-views-tests-pr.mjs", ["--shard", "1/5"], { PERF_CHANGED_FILE: file });
    assert.match(calls, /board-view.perf.test.tsx/);
    assert.match(calls, /comment-thread.perf.test.tsx/);
  }
  const packages = join(dir, "packages.txt");
  writeFileSync(packages, "github.com/multica-ai/multica/server/internal/daemon\n");
  const args = ["--shard", "1/3", "--packages-file", packages];
  const enabled = run("scripts/test-go-handler-shard.mjs", args);
  assert.match(enabled, /TestPerfRegressionGuard/);
  assert.match(enabled, /TestWorkspaceScopedTablesHaveNoRawInserts/);
  const disabled = run("scripts/test-go-handler-shard.mjs", args, { MULTICA_PERF_GUARD: "" });
  assert.doesNotMatch(disabled, /TestPerfRegressionGuard/);
});

test("performance proof runner parses before it starts migrations", () => {
  const result = spawnSync("bash", ["-n", "scripts/perf/regression-guard.sh"], { encoding: "utf8" });
  assert.equal(result.status, 0, result.stderr);
});

test("resolved views perf task retains dependency cache inputs", () => {
  const result = spawnSync("pnpm", ["exec", "turbo", "test", "--filter=@multica/views", "--dry=json"], {
    env: { ...process.env, MULTICA_PERF_GUARD: "1" }, encoding: "utf8", maxBuffer: 16 * 1024 * 1024,
  });
  assert.equal(result.status, 0, result.stderr);
  const task = JSON.parse(result.stdout).tasks.find((task) => task.taskId === "@multica/views#test");
  assert.ok(task.resolvedTaskDefinition.dependsOn.includes("^cache-inputs"), "views tests must hash dependency sources");
  for (const dependency of ["@multica/ui#cache-inputs", "@multica/core#cache-inputs"]) {
    assert.ok(task.dependencies.includes(dependency), `missing resolved dependency ${dependency}`);
  }
  assert.ok(task.environmentVariables.specified.env.includes("MULTICA_PERF_GUARD"));
});
