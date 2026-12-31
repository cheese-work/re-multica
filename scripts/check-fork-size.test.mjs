import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

const script = fileURLToPath(new URL("./check-fork-size.mjs", import.meta.url));
function fixture(t) {
  const cwd = mkdtempSync(join(tmpdir(), "fork-size-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("GIT_")));
  Object.assign(env, { GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_AUTHOR_NAME: "Test", GIT_AUTHOR_EMAIL: "test@example.invalid",
    GIT_COMMITTER_NAME: "Test", GIT_COMMITTER_EMAIL: "test@example.invalid" });
  const git = (...args) => execFileSync("git", args, { cwd, env, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();
  const put = (path, lines) => {
    mkdirSync(dirname(join(cwd, path)), { recursive: true });
    writeFileSync(join(cwd, path), "line\n".repeat(lines));
  };
  const commit = () => { git("add", "."); git("commit", "--allow-empty", "-m", "fixture"); return git("rev-parse", "HEAD"); };
  git("init", "-b", "main");
  commit();
  git("update-ref", "refs/remotes/upstream/main", "HEAD");
  git("update-ref", "refs/remotes/origin/main", "HEAD");
  const check = (args = [], metadata = {}) => spawnSync(process.execPath, [script, "--base", "origin/main", ...args], {
    cwd, env: { ...env, ...metadata }, encoding: "utf8",
  });
  return { git, put, commit, check };
}

test("a feature adds 301 lines above the former ceiling and prints all three counts", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 32141);
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/feature.go", 301);
  f.commit();
  const result = f.check([], { PR_TITLE: "feat: add an example", PR_BODY: "" });
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /PR size: 301 production lines/);
  assert.match(result.stdout, /Fork total: 32442 production lines/);
  assert.match(result.stdout, /Change against main: 301 production lines/);
});

test("a sync merge alone costs zero even while upstream advances", (t) => {
  const f = fixture(t);
  f.git("branch", "upstream-work");
  f.put("server/fork.go", 100); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("checkout", "upstream-work");
  f.put("server/upstream.go", 900); f.commit();
  f.git("update-ref", "refs/remotes/upstream/main", "HEAD");
  f.git("checkout", "main"); f.git("merge", "--no-ff", "upstream-work", "-m", "sync");
  const result = f.check();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /PR size: 0/);
  assert.match(result.stdout, /Fork total: 100/);
});

test("deleting production code produces a negative size", (t) => {
  const f = fixture(t); f.put("server/fork.go", 400); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/fork.go", 50); f.commit();
  const result = f.check();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /PR size: -350/);
});

test("new deletions of upstream code reduce the total and leave PR additions visible", (t) => {
  const f = fixture(t);
  f.put("server/upstream.go", 60);
  f.commit();
  f.git("update-ref", "refs/remotes/upstream/main", "HEAD");
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/upstream.go", 54);
  f.put("server/feature.go", 5);
  f.commit();
  const result = f.check();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /PR size: 5 production lines/);
  assert.match(result.stdout, /Fork total: -1 production lines/);
  assert.match(result.stdout, /Change against main: -1 production lines/);
});

test("stacked PRs exclude their own base and report the full change against main", (t) => {
  const f = fixture(t); f.put("server/lower.go", 301); const base = f.commit();
  f.put("packages/core/top.ts", 300); const head = f.commit();
  // Move the worktree away from head to prove --head measures commits, not files.
  f.git("checkout", "--detach", "origin/main");
  const result = f.check(["--base", base, "--head", head]);
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /PR size: 300/);
  assert.match(result.stdout, /Fork total: 601/);
  assert.match(result.stdout, /Change against main: 601/);
});

test("production filtering counts all supported languages and excludes tests, helpers and generated files", (t) => {
  const f = fixture(t);
  for (const path of ["server/main.go", "server/migrations/001.sql", "other/schema.sql",
    ...["ts", "tsx", "js", "jsx", "mjs", "css"].map(ext => `apps/web/main.${ext}`), "packages/core/main.ts",
    "server/internal/handler/test_connection.go", "packages/views/test-connection-button.tsx",
    "server/tool_spec.go", "packages/core/openapi-spec.ts"]) f.put(path, 1);
  for (const path of ["server/main_test.go", "server/internal/testutil/db.go", "server/internal/metrics/testutil.go",
    "server/fixtures/sample.sql", "packages/core/main.test.ts", "apps/web/main.spec.tsx",
    "apps/web/test-helpers.ts", "apps/web/__tests__/main.ts", "apps/web/__mocks__/main.js",
    "server/pkg/db/generated/db.go", "packages/core/paths/reserved-slugs.ts", "apps/docs/example.ts",
    "docs/example.go", "design/schema.sql", "fork-features/sample.go", "scripts/sample.go",
    ".github/sample.sql", ".agents/sample.go", ".claude/sample.sql", "e2e/sample.go", "root.ts"]) f.put(path, 1000);
  f.commit();
  const result = f.check();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /PR size: 14 /);
});

test("renames across the production boundary, unusual paths are counted", (t) => {
  const f = fixture(t); f.put("docs/example.go", 301); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("mv", "docs/example.go", "production.go"); f.commit();
  assert.match(f.check().stdout, /PR size: 301 production lines/);
  f.git("mv", "production.go", "docs/example.go"); f.commit();
  f.put("server/tab\tand\nnewline.go", 1); f.commit();
  assert.match(f.check().stdout, /PR size: 1 /);
});

test("unavailable counts are reported without failing the check", (t) => {
  const f = fixture(t);
  const missing = f.check(["--upstream", "missing-ref"]);
  assert.equal(missing.status, 0, missing.stderr);
  assert.match(missing.stdout, /Fork size unavailable: missing or invalid upstream ref/);

  f.put("server/binary.go", 1);
  writeFileSync(join(f.git("rev-parse", "--show-toplevel"), "server/binary.go"), Buffer.from([0, 1, 2]));
  f.commit();
  const binary = f.check();
  assert.equal(binary.status, 0, binary.stderr);
  assert.match(binary.stdout, /Fork size unavailable: cannot count binary production file/);
});
