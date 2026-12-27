import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

const workflow = readFileSync(new URL("../.github/workflows/ci.yml", import.meta.url), "utf8");
test("every Go worker uses the event boundary before selecting packages", () => {
  assert.match(workflow, /run: node --test [^\n]*scripts\/go-test-scope.test.mjs/);
  for (const job of ["backend-tests", "backend-agent-tests", "backend-handler-tests", "backend-migrate-tests"]) {
    const body = workflow.split(`  ${job}:`)[1].split(/\n  [a-z][a-z-]+:/)[0];
    assert.match(body, /EVENT_NAME: \$\{\{ github.event_name }}/);
    assert.match(body, /node scripts\/go-test-scope.mjs > "\$RUNNER_TEMP\/affected-go-packages.txt"/);
  }
});

test("main keeps non-import dependencies while PR diffs preserve rename sources and unusual names", (t) => {
  const root = mkdtempSync(join(tmpdir(), "go-push-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  for (const dir of ["scripts", "server/internal/daemon", "server/internal/handler", "server/cmd/multica", "bin"]) mkdirSync(join(root, dir), { recursive: true });
  for (const name of ["go-affected-packages.mjs", "go-test-scope.mjs"]) copyFileSync(new URL(name, import.meta.url), join(root, "scripts", name));
  const prefix = "github.com/multica-ai/multica/server";
  const graph = ["cmd/multica", "internal/daemon", "internal/handler", "internal/service", "internal/extension"].map(p => ({ ImportPath: `${prefix}/${p}`, Deps: [] }));
  writeFileSync(join(root, "bin/go"), `#!/bin/sh\nprintf '%s' '${graph.map(x => JSON.stringify(x)).join("\n")}'\n`, { mode: 0o755 });
  const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith("GIT_")));
  env.PATH = `${root}/bin:${env.PATH}`;
  const git = (...args) => execFileSync("git", args, { cwd: root, env, encoding: "utf8" }).trim();
  const put = (path, text) => writeFileSync(join(root, path), text);
  const commit = () => { git("add", "."); git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture"); return git("rev-parse", "HEAD"); };
  git("init", "-q");
  put("server/internal/handler/original.go", "original\n");
  const green = commit();
  put("server/internal/daemon/gc.go", "daemon\n");
  commit();
  const run = (event, base = green, cwd = root) => {
    const r = spawnSync(process.execPath, ["scripts/go-test-scope.mjs"], { cwd, env: { ...env, EVENT_NAME: event, PUSH_BASE_SHA: base }, encoding: "utf8" });
    assert.equal(r.status, 0, r.stderr);
    return r.stdout.trim().split("\n");
  };
  const prSubset = [`${prefix}/internal/daemon`, `${prefix}/internal/extension`];
  assert.deepEqual(run("pull_request"), prSubset, "valid PR control still narrows");
  // This CLI source is read by internal/service tests without a Go import edge.
  // Main must run ALL even though PR's import graph omits that test package.
  put("server/cmd/multica/probe.go", 'package main\nconst probe = "INSERT INTO lark_installation"\n');
  commit();
  assert.ok(!run("pull_request").includes(`${prefix}/internal/service`));
  assert.deepEqual(run("push"), ["ALL"], "source-scanning and CLI-building tests must run on main");
  for (const event of ["push", "schedule", "workflow_dispatch", "merge_group", "unknown"]) {
    assert.deepEqual(run(event), ["ALL"], `full suite required for ${event}`);
  }
  for (const base of ["", "0".repeat(40), "--help"]) assert.deepEqual(run("push", base), ["ALL"]);
  git("mv", "server/internal/handler/original.go", "server/internal/daemon/original.go");
  commit();
  assert.ok(run("pull_request").includes(`${prefix}/internal/handler`), "a move cannot hide the source package");
  put("server/internal/daemon/gc.go", "later daemon edit\n");
  commit();
  assert.deepEqual(run("push"), ["ALL"], "later CLI edits cannot suppress full main coverage");
  const beforeUnicode = git("rev-parse", "HEAD");
  put("server/internal/handler/é.go", "unicode\n");
  commit();
  assert.ok(run("pull_request", beforeUnicode).includes(`${prefix}/internal/handler`));
  put("server/migrations.sql", "schema\n");
  commit();
  assert.deepEqual(run("pull_request"), ["ALL"]);
  put("bin/go", "#!/bin/sh\nexit 1\n");
  assert.deepEqual(run("pull_request"), ["ALL"]);
});
