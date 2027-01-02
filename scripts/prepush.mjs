#!/usr/bin/env node
// Runs the CI checks that need no database for the files changed since
// origin/main. Usage: make prepush, or node scripts/prepush.mjs [--base <ref>]
import { execFileSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync, realpathSync } from "node:fs";
import { availableParallelism } from "node:os";
import { basename, dirname, join, matchesGlob } from "node:path";
import { fileURLToPath } from "node:url";

import { filters } from "./ci-scope.mjs";
import { CHECKS, runChecks } from "./run-frontend-quality.mjs";

// Go tests that scan the source tree, so a change anywhere can break them. They
// always run. Naming files instead of a package skips its TestMain, which may
// need a database, and the link of everything else the package imports.
export const GUARDS = [
  ["internal/testutil/ddl_guard_test.go"],
  ["internal/testutil/database_url.go", "internal/testutil/database_url_guard_test.go"],
  ["internal/agentsecret/guard_test.go", "internal/agentsecret/guard_norace_test.go"],
  ["internal/handler/workspace_write_fence_scan_test.go"],
  ["internal/handler/internal_error_boundary_test.go"],
  ["internal/service/agent_delete_test.go"],
  ["internal/extension/boundary_test.go", "internal/extension/e2e_scope_test.go"],
  ["internal/integrations/wecom/language_lint_test.go"],
  ["cmd/server/wecom_env_documented_test.go", "cmd/server/app_scope_env_test.go"],
  ["./internal/ciguard"],
];

// These guards need their package code. Select only the database-free tests.
const NAMED_GUARDS = [
  ["./cmd/multica", "TestRootHelpListsEveryCommand"],
  ["./internal/capability", "TestServerCheckCoverage"],
  ["./internal/capability", "TestLegacyServerRoleParity"],
  ["./cmd/migrate", "TestEveryConcurrentUpBuildHasCleanup"],
];

// Packages whose full suite takes over 20 s: only tests in changed files run.
export const SLOW_PACKAGES = new Set([
  "cmd/multica", "internal/daemon", "internal/daemon/execenv", "internal/daemon/localenv",
  "internal/daemon/repocache", "internal/qoderruntime", "pkg/agent",
]);

const bash = (name, script, ...args) => ({ name, command: "bash", args: ["-c", script, "bash", ...args] });
const node = (name, ...args) => ({ name, command: process.execPath, args });
const goTest = (name, ...args) =>
  bash(name, 'cd server && exec ../scripts/go-test-with-agent-cli-guard.sh -- go test "$@"', ...args);

// Go exits successfully when a -run selector matches no tests.
const namedGoGuard = (name, ...targets) => bash(`Guard ${name}`, `
  cd server || exit
  name=$1
  shift
  if output=$(../scripts/go-test-with-agent-cli-guard.sh -- go test "$@" 2>&1); then
    printf '%s\\n' "$output"
    grep -Fxq "=== RUN   $name" <<< "$output" || {
      echo "Go did not run $name" >&2
      exit 1
    }
  else
    status=$?
    printf '%s\\n' "$output" >&2
    exit "$status"
  fi`, name, "-v", "-count=1", "-run", `^${name}$`, ...targets);

function unitTests(root, goFiles) {
  const [fast, slow, skipped] = [[], [], []];
  for (const dir of new Set(goFiles.map((file) => dirname(file)))) {
    if (!existsSync(join(root, dir))) continue;
    const tests = readdirSync(join(root, dir)).filter((file) => file.endsWith("_test.go"));
    if (tests.length === 0) continue;
    const read = (file) => readFileSync(join(root, dir, file), "utf8");
    const pkg = dir.slice("server/".length);
    if (tests.some((file) => /DATABASE_URL|\bDatabaseURL\(/.test(read(file)))) {
      skipped.push(`${pkg} (needs a database)`);
    } else if (!SLOW_PACKAGES.has(pkg)) {
      fast.push(`./${pkg}`);
    } else {
      const names = tests.filter((file) => goFiles.includes(`${dir}/${file}`))
        .flatMap((file) => [...read(file).matchAll(/^func (Test[A-Z_0-9]\w*)\(t /gm)].map((match) => match[1]));
      if (names.length > 0) slow.push(goTest(`Changed tests in ${pkg}`, "-run", `^(${names.join("|")})$`, `./${pkg}`));
      else skipped.push(`${pkg} (slow, no changed test)`);
    }
  }
  return { checks: [...slow, ...(fast.length > 0 ? [goTest("Unit tests of changed packages", ...fast)] : [])], skipped };
}

export function selectChecks(root, files, base, hasUpstream = false, pr = {}) {
  const touches = (pattern) => files.some((file) => pattern.test(file));
  const inScope = (scope) => files.some((file) => filters[scope].some((glob) => matchesGlob(file, glob)));
  const checks = [node("Service adapter guard", "scripts/check-service-adapters.mjs", base, "--fetch-upstream")];
  const goFiles = files.filter((file) => /^server\/.+\.go$/.test(file));
  const units = unitTests(root, goFiles);
  if (touches(/^server\/(.+\.go|go\.(mod|sum))$/)) {
    checks.push(bash("Go vet", "cd server && go vet -tags agentintegration ./..."));
  }
  checks.push(...units.checks);
  const format = goFiles.filter((file) => existsSync(join(root, file)));
  if (format.length > 0) {
    // Some files on main are unformatted, so only report ones this branch broke.
    checks.push(bash("gofmt", `base=$1; shift; bad=
      for file in $(gofmt -l "$@"); do
        [ -n "$(git show "$base:$file" 2>/dev/null | gofmt -l)" ] || bad="$bad $file"
      done
      [ -z "$bad" ] || { echo "run: gofmt -w$bad"; exit 1; }`, base, ...format));
  }
  if (touches(/^server\/(pkg\/db|migrations|ee|sqlc\.yaml)/)) {
    checks.push(bash("Generated SQL is current", "make sqlc SQLC_CMD=diff"));
  }
  const productChanges = touches(/^(server|apps|packages)\//);
  if (productChanges || touches(/^(fork-features\/|FORK-FEATURES\.md$)/)) {
    const known = hasUpstream ? ["--upstream", "upstream/main"] : [];
    if (pr.title?.trim()) known.push("--pr-env");
    else if (productChanges) units.skipped.push("PR feature coverage (set PR_TITLE and PR_BODY to the planned PR text)");
    checks.push(node("Fork entries", "scripts/check-fork-features.mjs", "--base", base, ...known));
  }
  if (hasUpstream) {
    checks.push(node("Fork size", "scripts/check-fork-size.mjs", "--base", base));
  } else {
    units.skipped.push("Fork size (missing upstream/main; fetch the upstream main ref)");
  }
  if (touches(/^server\/migrations\//)) {
    const upstream = hasUpstream ? ["--upstream", "upstream/main"] : [];
    checks.push(node("Migration numbers", "scripts/check-migration-numbers.mjs", "--base", base));
    checks.push(node("Fork migration range", "scripts/check-fork-migration-range.mjs", "--base", base, ...upstream));
    checks.push(namedGoGuard("TestMigrationsNoForeignKeysOrCascades",
      "internal/migrations/migrations_lint_test.go", "internal/migrations/concurrent_index.go"));
  }
  if (inScope("quality")) {
    // Replaces `pnpm test:scripts`, which starts one process per core.
    checks.push(node("Test repository scripts", "--test", "--test-concurrency=2", "scripts/**/*.test.mjs"));
    checks.push(...CHECKS.filter((check) => check.args[0] !== "test:scripts"));
  } else {
    checks.push(node("CI path scopes", "--test", "scripts/ci-scope.test.mjs"));
  }
  if (touches(/^(apps|packages)\//)) {
    checks.push({ name: "Typecheck and lint changed packages", command: "pnpm", args: ["exec", "turbo", "typecheck", "lint",
      "--concurrency=2", `--filter=[${base}]`, "--filter=!@multica/desktop", "--filter=!@multica/mobile"] });
  }
  if (touches(/^packages\/views\//)) {
    checks.push({ name: "Views copy hygiene", command: "pnpm",
      args: ["--filter", "@multica/views", "test", "locales/copy-hygiene.test.ts"] });
  }
  // No short timeout: the agentsecret guard compiles packages while it runs.
  checks.push(...GUARDS.map((guard) => goTest(`Guard ${basename(guard[0])}`, "-count=1", ...guard)));
  if (files.includes(".multica/environments.toml")) {
    checks.push(namedGoGuard("TestRepositoryConfigParses", "./internal/daemon/localenv"));
  }
  checks.push(...NAMED_GUARDS.map(([pkg, name]) => namedGoGuard(name, pkg)));
  return { checks, skipped: units.skipped };
}

async function main() {
  const started = performance.now();
  const root = fileURLToPath(new URL("..", import.meta.url));
  // A Git hook exports GIT_DIR, which would point the temporary repositories
  // that tests create at this one. The database address is unreachable so that
  // no test can write to a running development database. PWD must be the real
  // path, or Go reports files under a symlinked checkout at a second path.
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !/^(GIT_|REDIS_)/.test(key)));
  Object.assign(env, { DATABASE_URL: "postgres://127.0.0.1:1/none?sslmode=disable&connect_timeout=1", GOMAXPROCS: "2", PWD: root });
  const git = (...args) => execFileSync("git", args, { cwd: root, env, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
  const flag = process.argv.indexOf("--base");
  const base = git("merge-base", flag > 0 ? process.argv[flag + 1] : "origin/main", "HEAD").trim();
  const files = [git("diff", "--name-only", "-z", base), git("ls-files", "--others", "--exclude-standard", "-z")]
    .join("").split("\0").filter(Boolean);
  let upstreamFetchFailed = false;
  if (!git("for-each-ref", "refs/remotes/upstream/main") && files.some((file) => /^(server|apps|packages)\//.test(file))) {
    try {
      execFileSync("git", ["fetch", "--no-tags", "https://github.com/multica-ai/multica.git", "+main:refs/remotes/upstream/main"],
        { cwd: root, env, stdio: "inherit" });
    } catch {
      upstreamFetchFailed = true;
      console.error("Fork size could not fetch upstream/main. The remaining checks will still run.");
    }
  }
  const hasUpstream = git("for-each-ref", "refs/remotes/upstream/main") !== "";

  const { checks, skipped } = selectChecks(root, files, base, hasUpstream, { title: env.PR_TITLE });
  if (checks.some((check) => check.command === "pnpm") && !existsSync(join(root, "node_modules"))) {
    throw new Error("these changes need the frontend dependencies; run: pnpm install");
  }
  // Each check may use two cores, so this leaves about a quarter of them free.
  const concurrency = Math.max(1, Math.floor((availableParallelism() * 3) / 8));
  console.log(`prepush: ${checks.length} checks for ${files.length} changed files, ${concurrency} at a time`);
  const results = await runChecks(checks, { concurrency, cwd: root, env });
  const failed = results.filter((result) => !result.ok);
  for (const result of [...results.filter((item) => item.ok), ...failed]) {
    console.log(`${result.ok ? "PASS" : "FAIL"} ${result.name} (${(result.durationMs / 1000).toFixed(1)}s)`);
    if (!result.ok) console.error(result.output.trimEnd());
    else if (result.name === "Fork size") console.log(result.output.trimEnd());
  }
  for (const reason of skipped) console.log(`NOT-RUN ${reason}`);
  console.log(`prepush: ${results.length - failed.length}/${results.length} passed in ${((performance.now() - started) / 1000).toFixed(1)}s`);
  if (failed.length > 0 || upstreamFetchFailed) process.exitCode = 1;
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  main().catch((error) => {
    console.error(`prepush: ${error.stderr || error.message}`);
    process.exitCode = 2;
  });
}
