import assert from "node:assert/strict";
import { existsSync, readFileSync, mkdtempSync, mkdirSync, writeFileSync, rmSync } from "node:fs";
import { execFileSync, spawnSync } from "node:child_process";
import { tmpdir } from "node:os";
import { runChecks } from "./run-frontend-quality.mjs";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { GUARDS, selectChecks, SLOW_PACKAGES } from "./prepush.mjs";

const root = fileURLToPath(new URL("..", import.meta.url));
const names = (files) => selectChecks(root, files, "base").checks.map((check) => check.name);

test("guards run even when nothing they own changed", () => {
  const namedGuards = [
    ["./cmd/multica", "TestRootHelpListsEveryCommand"],
    ["./internal/capability", "TestServerCheckCoverage"],
    ["./internal/capability", "TestLegacyServerRoleParity"],
    ["./cmd/migrate", "TestEveryConcurrentUpBuildHasCleanup"],
  ];
  for (const files of [[], ["README.md"], ["apps/web/app/layout.tsx"]]) {
    const { checks } = selectChecks(root, files, "base");
    assert.ok(checks.some((check) => check.name === "Service adapter guard"));
    const guards = checks.filter((check) => check.name.startsWith("Guard "));
    for (const [pkg, name] of namedGuards) {
      const check = guards.find(({ name: label }) => label === `Guard ${name}`);
      assert.ok(check, `missing ${name} in ${pkg}`);
      assert.ok(check.args.includes(pkg));
      assert.ok(check.args.includes("-run"), `missing test selector for ${pkg}`);
      assert.equal(check.args[check.args.indexOf("-run") + 1], `^${name}$`);
    }
    assert.equal(guards.length, GUARDS.length + namedGuards.length);
  }
});

test("named guards fail if Go exits successfully without running the selected test", async (t) => {
  const cwd = mkdtempSync(join(tmpdir(), "prepush-named-guard-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  mkdirSync(join(cwd, "server"));
  mkdirSync(join(cwd, "scripts"));
  const wrapper = join(cwd, "scripts/go-test-with-agent-cli-guard.sh");
  const check = selectChecks(root, [], "base").checks.find(
    ({ name }) => name === "Guard TestServerCheckCoverage",
  );
  assert.ok(check);

  writeFileSync(wrapper, "#!/bin/sh\nprintf '%s\\n' 'testing: warning: no tests to run' 'PASS'\n", { mode: 0o755 });
  const [missing] = await runChecks([check], { cwd });
  assert.equal(missing.ok, false, missing.output);
  assert.match(missing.output, /did not run TestServerCheckCoverage/);

  writeFileSync(wrapper, "#!/bin/sh\nprintf '%s\\n' '=== RUN   TestServerCheckCoverage' 'PASS'\n");
  const [matched] = await runChecks([check], { cwd });
  assert.equal(matched.ok, true, matched.output);
});

test("copy hygiene runs only for changes under packages/views", () => {
  const { checks } = selectChecks(root, ["packages/views/issue/example.tsx"], "base");
  const check = checks.find(({ name }) => name === "Views copy hygiene");
  assert.equal(check?.command, "pnpm");
  assert.deepEqual(check.args, ["--filter", "@multica/views", "test", "locales/copy-hygiene.test.ts"]);
  assert.ok(!names(["packages/views-extra/example.tsx"]).includes(check.name));
});

test("foreign-key lint runs only for changes under server/migrations", () => {
  const { checks } = selectChecks(root, ["server/migrations/990001_x.up.sql"], "base");
  const check = checks.find(({ name }) => name === "Guard TestMigrationsNoForeignKeysOrCascades");
  assert.ok(check?.args.includes("^TestMigrationsNoForeignKeysOrCascades$"));
  assert.ok(check.args.includes("internal/migrations/migrations_lint_test.go"));
  assert.ok(!names(["server/internal/migrations/example.go"]).includes(check.name));
});

test("guard files and slow packages exist", () => {
  for (const path of [...GUARDS.flat(), ...SLOW_PACKAGES]) assert.ok(existsSync(join(root, "server", path)), path);
});

test("checks follow the changed files", () => {
  assert.ok(!names(["README.md"]).includes("Go vet"));
  assert.ok(!names(["server/internal/cli/client.go"]).includes("Typecheck and lint changed packages"));
  assert.ok(names(["server/internal/cli/client.go"]).includes("Unit tests of changed packages"));
  assert.ok(names(["server/pkg/db/queries/issue.sql"]).includes("Generated SQL is current"));
  assert.ok(names(["server/migrations/990001_x.up.sql"]).includes("Fork migration range"));
  assert.ok(names(["packages/core/index.ts"]).includes("Typecheck and lint changed packages"));
});

test("environment declaration changes run the daemon's repository config test", () => {
  assert.ok(names([".multica/environments.toml"]).includes("Guard TestRepositoryConfigParses"));
  assert.ok(!names(["README.md"]).includes("Guard TestRepositoryConfigParses"));
});

test("database packages are reported and slow ones run only their changed tests", () => {
  const result = selectChecks(root, [
    "server/internal/handler/issue.go",
    "server/internal/daemon/client.go",
    "server/cmd/multica/cmd_auth_test.go",
  ], "base");
  assert.deepEqual(result.skipped, ["internal/handler (needs a database)", "internal/daemon (slow, no changed test)",
    "PR feature coverage (set PR_TITLE and PR_BODY to the planned PR text)",
    "Fork size (missing upstream/main; fetch the upstream main ref)"]);
  const slow = result.checks.find((check) => check.name === "Changed tests in cmd/multica");
  const run = new RegExp(slow.args[slow.args.indexOf("-run") + 1]);
  assert.ok(!run.test("TestMain"));
  const declared = readFileSync(join(root, "server/cmd/multica/cmd_auth_test.go"), "utf8").match(/^func (Test\w+)\(t /m)[1];
  assert.ok(run.test(declared));
});

test("author preflight checks PR feature coverage with planned title and body", () => {
  const { checks } = selectChecks(root, ["server/example.go"], "base", true, { title: "feat: example", body: "" });
  assert.ok(checks.find(check => check.name === "Fork entries").args.includes("--pr-env"));
});

test("database URL helper callers stay out of database-free checks", () => {
  const { checks, skipped } = selectChecks(root, [
    "server/internal/querycancel/querycancel_test.go",
  ], "base");
  assert.ok(skipped.includes("internal/querycancel (needs a database)"));
  assert.ok(!checks.some((check) => check.name === "Unit tests of changed packages"));
});


test("fork size is reported locally for a feature without receipts", async (t) => {
  const cwd = mkdtempSync(join(tmpdir(), "prepush-size-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("GIT_")));
  Object.assign(env, { GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_AUTHOR_NAME: "Test", GIT_AUTHOR_EMAIL: "test@example.invalid",
    GIT_COMMITTER_NAME: "Test", GIT_COMMITTER_EMAIL: "test@example.invalid", PR_TITLE: "", PR_BODY: "" });
  const git = (...args) => execFileSync("git", args, { cwd, env, encoding: "utf8", stdio: "pipe" }).trim();
  const put = (path, content) => writeFileSync(join(cwd, path), content);
  const commit = () => { git("add", "."); git("commit", "--allow-empty", "-m", "fixture"); };
  mkdirSync(join(cwd, "scripts")); mkdirSync(join(cwd, "server"));
  put("scripts/check-fork-size.mjs", readFileSync(join(root, "scripts/check-fork-size.mjs")));
  git("init", "-b", "main"); commit();
  git("update-ref", "refs/remotes/upstream/main", "HEAD");
  put("server/feature.go", "line\n".repeat(32141)); commit();
  git("update-ref", "refs/remotes/origin/main", "HEAD");
  put("server/feature.go", "line\n".repeat(32442)); commit();
  env.PR_TITLE = "feat: new behavior";
  const check = selectChecks(cwd, ["server/feature.go"], "origin/main", true).checks.find(c => c.name === "Fork size");
  assert.ok(check);
  const [result] = await runChecks([check], { cwd, env });
  assert.equal(result.ok, true, result.output);
  assert.match(result.output, /PR size: 301 production lines/);
  const missing = selectChecks(cwd, [], "origin/main", false);
  assert.ok(!missing.checks.some(c => c.name === "Fork size"));
  assert.ok(missing.skipped.some(reason => /Fork size.*upstream\/main/.test(reason)));
  for (const script of ["prepush.mjs", "ci-scope.mjs", "run-frontend-quality.mjs", "check-service-adapters.mjs"]) {
    put(`scripts/${script}`, readFileSync(join(root, "scripts", script)));
  }
  mkdirSync(join(cwd, ".github"));
  for (const file of ["ci-paths.json", "ci-e2e-exclude.json"]) {
    put(`.github/${file}`, readFileSync(join(root, ".github", file)));
  }
  commit(); git("update-ref", "refs/remotes/origin/main", "HEAD");
  git("update-ref", "-d", "refs/remotes/upstream/main");
  const cli = spawnSync(process.execPath, ["scripts/prepush.mjs"], { cwd, env, encoding: "utf8" });
  assert.match(cli.stdout, /NOT-RUN Fork size \(missing upstream\/main/, cli.stderr);
  assert.doesNotMatch(cli.stdout, /PASS Fork size/);
  put("scripts/check-fork-features.mjs", "");
  commit(); git("update-ref", "refs/remotes/origin/main", "HEAD");
  put("server/feature.go", "changed\n");
  git("config", "url.file:///nonexistent-upstream-for-test.insteadOf", "https://github.com/multica-ai/multica.git");
  const offline = spawnSync(process.execPath, ["scripts/prepush.mjs"], { cwd, encoding: "utf8", env: {
    ...env, PR_TITLE: "", PR_BODY: "",
  } });
  assert.equal(offline.status, 1, offline.stderr);
  assert.match(offline.stderr, /could not fetch upstream\/main/);
  assert.match(offline.stdout, /PASS Fork entries/);
  assert.match(offline.stdout, /NOT-RUN PR feature coverage .*PR_TITLE and PR_BODY/);
});
