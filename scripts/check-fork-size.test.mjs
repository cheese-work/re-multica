import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, mkdirSync, rmSync, writeFileSync, readFileSync } from "node:fs";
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
    GIT_COMMITTER_NAME: "Test", GIT_COMMITTER_EMAIL: "test@example.invalid", PR_BODY: "", PR_TITLE: "fix: repair regression" });
  const git = (...args) => execFileSync("git", args, { cwd, env, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();
  const put = (path, lines) => {
    mkdirSync(dirname(join(cwd, path)), { recursive: true });
    writeFileSync(join(cwd, path), "line\n".repeat(lines));
  };
  const commit = () => { git("add", "."); git("commit", "--allow-empty", "-m", "fixture"); return git("rev-parse", "HEAD"); };
  git("init", "-b", "main");
  const ceiling = n => { mkdirSync(join(cwd, "scripts"), { recursive: true }); writeFileSync(join(cwd, "scripts/check-fork-size.mjs"), readFileSync(script, "utf8").replace(/^const FORK_TOTAL_CEILING = \d+;$/m, `const FORK_TOTAL_CEILING = ${n};`)); };
  ceiling(32640);
  commit();
  git("update-ref", "refs/remotes/upstream/main", "HEAD");
  git("update-ref", "refs/remotes/origin/main", "HEAD");
  const check = (args = [], body = "", title = "fix: repair regression", extraEnv = {}) => spawnSync(process.execPath, [script, "--base", "origin/main", ...args], {
    cwd, env: { ...env, GITHUB_EVENT_PATH: "", PR_BODY: body, PR_TITLE: title, ...extraEnv }, encoding: "utf8",
  });
  const workflow = readFileSync(new URL("../.github/workflows/upstream-conflicts.yml", import.meta.url), "utf8");
  const block = workflow.split("      - name: Check fork size")[1].split("      - name: Check fork entries")[0]
    .split("        run: |\n")[1].split("\n").map(line => line.replace(/^          /, "")).join("\n");
  const workflowCheck = (body = "", title = "fix: repair regression", extraEnv = {}) => spawnSync("bash", ["-e", "-o", "pipefail", "-c", block], { cwd, env: { ...env,
    PR_BODY: body, PR_TITLE: title, GITHUB_STEP_SUMMARY: join(cwd, ".git", "summary.md"), BASE_SHA: git("rev-parse", "origin/main"), HEAD_SHA: git("rev-parse", "HEAD"), ...extraEnv }, encoding: "utf8" });
  const receipt = (lines) => {
    mkdirSync(join(cwd, "fork-features/size-exemptions"), { recursive: true });
    writeFileSync(join(cwd, "fork-features/size-exemptions/test.json"), JSON.stringify({ lines, repayment: "Remove adapter after upstream acceptance" }));
  };
  return { git, put, commit, check, ceiling, workflowCheck, receipt };
}

test("300 production lines pass and 301 fail, with all three counts printed", (t) => {
  const f = fixture(t);
  f.put("server/feature.go", 300); f.ceiling(300); f.commit();
  const pass = f.check();
  assert.equal(pass.status, 0, pass.stderr);
  assert.match(pass.stdout, /PR size: 300/);
  assert.match(pass.stdout, /Fork total: 300/);
  assert.match(pass.stdout, /Change against main: 300/);
  f.put("server/feature.go", 301); f.commit();
  const fail = f.check();
  assert.equal(fail.status, 1, fail.stderr);
  assert.match(fail.stderr, /300/);
  assert.match(fail.stdout, /PR size: 301/);
});

test("301 needs a nonempty exemption on its own line", (t) => {
  const f = fixture(t); f.put("apps/web/feature.tsx", 301); f.ceiling(301); f.commit();
  for (const body of ["", "Fork size exemption:", "Fork size exemption:\nNo reason on the line", "text Fork size exemption: reason"]) {
    assert.equal(f.check([], body).status, 1, body);
  }
  assert.equal(f.check([], "Summary\nFork size exemption: security - compatibility adapter exposes credentials\n").status, 0);
});

test("a sync merge alone costs zero even while upstream advances", (t) => {
  const f = fixture(t);
  f.git("branch", "upstream-work");
  f.put("server/fork.go", 100); f.ceiling(100); f.commit();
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
  const f = fixture(t); f.put("server/fork.go", 400); f.ceiling(400); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/fork.go", 50); f.ceiling(50); f.commit();
  const result = f.check();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /PR size: -350/);
});

test("deleting upstream lines cannot fund a feature above the ceiling", (t) => {
  const f = fixture(t);
  f.put("server/registrations.go", 60); f.commit();
  f.git("update-ref", "refs/remotes/upstream/main", "HEAD");
  f.put("server/fork.go", 50); f.ceiling(45); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");

  f.put("server/registrations.go", 54);
  f.put("server/feature.go", 5);
  f.commit();
  const upstreamRemoval = f.check([], "", "feat: register a feature");
  assert.equal(upstreamRemoval.status, 1, upstreamRemoval.stdout);
  assert.match(upstreamRemoval.stderr, /upstream deletions/);
  assert.match(upstreamRemoval.stdout, /PR size: 5 /);

  f.put("server/registrations.go", 60);
  f.put("server/fork.go", 45);
  f.commit();
  const forkRemoval = f.check([], "", "feat: register a feature");
  assert.equal(forkRemoval.status, 0, forkRemoval.stderr);
  assert.match(forkRemoval.stdout, /PR size: 0 /);
});

test("stacked PRs exclude their own base and report the full change against main", (t) => {
  const f = fixture(t); f.put("server/lower.go", 301); const base = f.commit();
  f.put("packages/core/top.ts", 300); f.ceiling(300); const head = f.commit();
  // Move the worktree away from head to prove --head measures commits, not files.
  f.git("checkout", "--detach", "origin/main");
  const result = f.check(["--base", base, "--head", head]);
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /PR size: 300/);
  assert.match(result.stdout, /Fork total: 601/);
  assert.match(result.stdout, /Change against main: 601/);
});

test("missing refs, unrelated histories and binary production content fail closed", (t) => {
  const f = fixture(t);
  for (const key of ["base", "head", "main", "upstream"]) {
    const result = f.check([`--${key}`, "missing-ref"], "Fork size exemption: reason");
    assert.equal(result.status, 1);
    assert.match(result.stderr, new RegExp(`missing or invalid ${key} ref`));
  }
  assert.equal(f.check(["--unknown", "HEAD"]).status, 1);
  f.git("checkout", "--orphan", "unrelated"); f.put("unrelated.txt", 1); f.commit();
  assert.equal(f.check().status, 1);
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
  f.ceiling(14); f.commit();
  const result = f.check();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /PR size: 14 /);
});

test("renames across the production boundary, unusual paths and binaries are counted safely", (t) => {
  const f = fixture(t); f.put("docs/example.go", 301); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("mv", "docs/example.go", "production.go"); f.commit();
  assert.equal(f.check().status, 1);
  f.git("mv", "production.go", "docs/example.go"); f.commit();
  f.put("server/tab\tand\nnewline.go", 1); f.ceiling(1); f.commit();
  assert.match(f.check().stdout, /PR size: 1 /);
  f.put("server/binary.go", 1);
  writeFileSync(join(f.git("rev-parse", "--show-toplevel"), "server/binary.go"), Buffer.from([0, 1, 2]));
  f.commit();
  const binary = f.check([], "Fork size exemption: reason");
  assert.equal(binary.status, 1);
  assert.match(binary.stderr, /cannot count binary production file/);
});


test("total ceiling blocks incremental growth, permits a reviewed exemption, and cannot rise", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 32640); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/small.go", 1); f.commit();
  assert.equal(f.check().status, 1);
  assert.match(f.check().stderr, /ceiling/);
  f.receipt(1); f.commit();
  assert.equal(f.check([], "Fork size exemption: fix - broken retry").status, 0);
  f.ceiling(32641); f.commit();
  assert.equal(f.check([], "Fork size exemption: fix - broken retry").status, 1);
});

test("a fix exemption refuses a new CLI flag and permits edits to an existing flag", (t) => {
  const f = fixture(t);
  const path = join(f.git("rev-parse", "--show-toplevel"), "server/cmd/multica/cmd_workspace.go");
  const source = help => `package main

func init() {
  workspaceUpdateCmd.Flags().String("name", "", "${help}")
}
`;
  f.put("server/existing.go", 32640);
  f.put("server/cmd/multica/cmd_workspace.go", 0);
  writeFileSync(path, source("Workspace name"));
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");

  const body = "Fork size exemption: fix - repair workspace update";
  writeFileSync(path, source("New workspace name").replace("}\n", '  workspaceUpdateCmd.Flags().String("transition-evidence-gate", "", "Scope the gate")\n}\n'));
  f.receipt(1);
  f.commit();
  const fail = f.check([], body);
  assert.equal(fail.status, 1, fail.stdout);
  assert.match(fail.stderr, /fix exemption cannot add a CLI flag/);

  writeFileSync(path, source("New workspace name"));
  f.put("server/repair.go", 1);
  f.commit();
  const pass = f.check([], body);
  assert.equal(pass.status, 0, pass.stderr);
});

test("every reduction ratchets the ceiling to the reached total", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 100); f.commit();
  assert.equal(f.check().status, 1);
  assert.match(f.check().stderr, /lower.*100/);
  f.ceiling(100); f.commit();
  assert.equal(f.check().status, 0, f.check().stderr);
  f.ceiling(99); f.commit();
  assert.equal(f.check().status, 1);
});


for (const legacy of ["absent", "old"]) {
  test(`workflow checks a stale head with ${legacy} size script against main's budget`, (t) => {
    const f = fixture(t);
    f.put("server/existing.go", 100);
    if (legacy === "absent") f.git("rm", "-f", "scripts/check-fork-size.mjs");
    else writeFileSync(join(f.git("rev-parse", "--show-toplevel"), "scripts/check-fork-size.mjs"), 'console.log("old size check");\n');
    f.commit(); f.git("branch", "stale");
    f.ceiling(100); f.commit();
    f.put("server/existing.go", 50); f.ceiling(50); f.commit();
    f.git("update-ref", "refs/remotes/origin/main", "HEAD");
    f.git("checkout", "stale");
    f.put("docs/note.md", 1); f.commit();
    const docs = f.workflowCheck();
    assert.equal(docs.status, 0, docs.stderr);
    assert.match(docs.stdout, /Projected fork total: 50 /);
    // Restore the legacy tree after the workflow checked out main's script.
    if (legacy === "absent") f.git("rm", "-f", "scripts/check-fork-size.mjs");
    else writeFileSync(join(f.git("rev-parse", "--show-toplevel"), "scripts/check-fork-size.mjs"), 'console.log("old size check");\n');
    f.put("server/new.go", 1); f.commit();
    const growth = f.workflowCheck();
    assert.equal(growth.status, 1, growth.stdout);
    assert.match(growth.stderr, /ceiling/);
    assert.match(growth.stdout, /Projected fork total: 51 /);
  });
}

test("an unchanged stale ceiling uses main's lowered ceiling for a docs PR", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 100); f.ceiling(100); f.commit(); f.git("branch", "stale");
  f.put("server/existing.go", 50); f.ceiling(50); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("checkout", "stale"); f.put("docs/note.md", 1); f.commit();
  assert.equal(f.check().status, 0, f.check().stderr);
  f.ceiling(101); f.commit();
  assert.equal(f.check([], "Fork size exemption: fix - broken retry").status, 1);
});


test("deletions recover an exempted main above its ceiling without another exemption", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 200); f.ceiling(100); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/existing.go", 190); f.commit();
  const deletion = f.check();
  assert.equal(deletion.status, 0, deletion.stderr);
  assert.match(deletion.stdout, /PR size: -10 /);
  assert.match(deletion.stdout, /Projected fork total: 190 /);
  f.put("server/new.go", 11); f.commit();
  assert.equal(f.check().status, 1); // a net addition still needs an exemption
  f.put("server/new.go", 0); f.put("server/existing.go", 90); f.commit();
  assert.equal(f.check().status, 1); // reaching below the ceiling must ratchet it
  assert.match(f.check().stderr, /lower.*90/);
  f.ceiling(90); f.commit();
  assert.equal(f.check().status, 0, f.check().stderr);
});


test("exemptions require a per-PR debt receipt and include existing merged debt", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 32640); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/new.go", 20); f.commit();
  const body = "Fork size exemption: fix - broken retry";
  const missing = f.check([], body);
  assert.equal(missing.status, 1, missing.stdout);
  assert.match(missing.stderr, /debt receipt/);
  const receipt = join(f.git("rev-parse", "--show-toplevel"), "fork-features/size-exemptions/new.json");
  mkdirSync(dirname(receipt), { recursive: true });
  writeFileSync(receipt, JSON.stringify({ lines: 20, repayment: "Remove the compatibility adapter when upstream ships it" }));
  f.commit();
  const accepted = f.check([], body);
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /Projected exemption debt: 20/);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const merged = f.check();
  assert.equal(merged.status, 0, merged.stderr);
  assert.match(merged.stdout, /Merged exemption debt: 20/);
  assert.match(merged.stdout, /Remove the compatibility adapter/);
  f.put("server/new.go", 10); f.commit();
  const repayment = f.check();
  assert.equal(repayment.status, 0, repayment.stderr);
  assert.match(repayment.stdout, /Projected exemption debt: 10/);
});


test("debt receipts reject wrong amounts, blank plans and edits to merged grants", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 32640); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/new.go", 20); f.receipt(19); f.commit();
  const body = "Fork size exemption: fix - broken retry";
  assert.match(f.check([], body).stderr, /debt receipt must record 20/);
  const path = join(f.git("rev-parse", "--show-toplevel"), "fork-features/size-exemptions/test.json");
  writeFileSync(path, JSON.stringify({ lines: 20, repayment: " " })); f.commit();
  assert.match(f.check([], body).stderr, /invalid debt receipt/);
  f.receipt(20); f.commit();
  assert.equal(f.check([], body).status, 0);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.receipt(21); f.commit();
  assert.match(f.check().stderr, /debt receipt is immutable/);
});

test("concurrent exempted branches add their own receipts against updated main", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 32640); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("branch", "parallel");
  f.put("server/first.go", 20); f.receipt(20); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("checkout", "parallel");
  f.put("server/second.go", 30); f.receipt(30);
  f.git("add", ".");
  f.git("mv", "fork-features/size-exemptions/test.json", "fork-features/size-exemptions/second.json"); f.commit();
  const result = f.check([], "Fork size exemption: fix - broken retry");
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /Merged exemption debt: 20/);
  assert.match(result.stdout, /Projected exemption debt: 50/);
});


test("initial receipt bootstraps exactly the 602 already-merged lines", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 33242); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const path = join(f.git("rev-parse", "--show-toplevel"), "fork-features/size-exemptions/initial.json");
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, JSON.stringify({ lines: 602, repayment: "No committed removal yet" })); f.commit();
  const result = f.check();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /Merged exemption debt: 602/);
  assert.match(result.stdout, /Projected exemption debt: 602/);
  f.put("server/new.go", 1); f.commit();
  assert.match(f.check([], "Fork size exemption: fix - broken retry").stderr, /debt receipt must record 1/);
});


test("only classified fixes and security may grow above the ceiling", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110); f.ceiling(100); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/new.go", 1); f.receipt(1); f.commit();
  for (const [body, title] of [
    ["", "feat: new feature"],
    ["Fork size exemption: owner ordered feature", "feat: new feature"],
    ["Fork size exemption: fix - broken retry", "feat: new feature"],
    ["Fork size exemption: fix - ", "fix: retry"],
    ["Fork size exemption: security -", "security: guard"],
    ["Fork size exemption: feature - requested", "fix: feature"],
  ]) {
    const result = f.check([], body, title);
    assert.equal(result.status, 1, body + result.stdout);
    assert.match(result.stderr, /remove as many net production lines as the PR adds, in the same PR/);
  }
  for (const [body, title] of [
    ["Fork size exemption: fix - broken retry", "fix: retry"],
    ["Fork size exemption: fix - broken retry", "fix(cli)!: retry [squash]"],
    ["Fork size exemption: security - exposed credential", "ci: guard"],
  ]) {
    const result = f.check([], body, title);
    assert.equal(result.status, 0, result.stderr);
  }
});


test("plain git revert repays an exempted grant and removes its receipt", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110); f.ceiling(100); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/new.go", 20); f.receipt(20); const grant = f.commit();
  const accepted = f.check([], "Fork size exemption: fix - broken retry");
  assert.equal(accepted.status, 0, accepted.stderr);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("revert", "--no-edit", grant);
  const result = f.check();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /Projected exemption debt: 10/);
});

test("receipts cannot be deleted without enough production repayment", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110); f.ceiling(100); f.receipt(10); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("rm", "fork-features/size-exemptions/test.json"); f.commit();
  assert.equal(f.check().status, 1);
  f.put("server/existing.go", 109); f.commit();
  assert.equal(f.check().status, 1);
});

test("a zero-growth feature above the ceiling needs no exemption", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110); f.ceiling(100); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/existing.go", 100); f.put("server/feature.go", 10); f.commit();
  const result = f.check([], "", "feat: replacement");
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /PR size: 0 /);
});


test("workflow applies main policy to a receipt-aware stale head and passes metadata", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110); f.ceiling(100); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const cwd = f.git("rev-parse", "--show-toplevel");
  writeFileSync(join(cwd, "scripts/check-fork-size.mjs"), 'function debtReceipts() {}\nconsole.log("old permissive check");\n');
  f.put("server/new.go", 1); f.receipt(1); f.commit();
  const denied = f.workflowCheck("Fork size exemption: owner ordered feature", "feat: addition");
  assert.equal(denied.status, 1, denied.stdout);
  assert.match(denied.stderr, /remove as many net production lines/);
  assert.equal(f.workflowCheck("Fork size exemption: fix - broken retry", "feat: addition").status, 1);
  const accepted = f.workflowCheck("Fork size exemption: fix - broken retry", "fix(cli): retry");
  assert.equal(accepted.status, 0, accepted.stderr);
  const workflow = readFileSync(new URL("../.github/workflows/upstream-conflicts.yml", import.meta.url), "utf8");
  assert.match(workflow, /PR_TITLE: \$\{\{ github.event.pull_request.title \}\}/);
  assert.match(workflow, /types: \[[^\]]*edited[^\]]*\]/);
});

test("RC-762 one-time receipt accepts only its exact name, approval and 207-line cap", (t) => {
 const f=fixture(t);
 f.put("server/existing.go",110); f.ceiling(100);
 const cwd=f.git("rev-parse","--show-toplevel");
 const policy=join(cwd,"scripts/check-fork-size.mjs");
 writeFileSync(policy,readFileSync(policy,"utf8").replace(/const rc762Once = once [\s\S]*?oncePath\) === "";/,"const rc762Once = false;"));
 f.commit();
 f.git("update-ref","refs/remotes/origin/main","HEAD");
 const directory=join(cwd,"fork-features/size-exemptions");
 mkdirSync(directory,{recursive:true});
 const exact=join(directory,"rc-762-package-run-token.json");
 const putReceipt=(path,lines,approval="01a2b7d5-336a-74b1-aded-c572c7b22951")=>{ mkdirSync(directory,{recursive:true}); writeFileSync(path,JSON.stringify({lines,approval,repayment:"No removal committed; upstream adoption or equivalent production deletion"})); };
 f.put("server/new.go",207); f.commit();
 const check=()=>f.check([],"","feat(github): metadata token (RC-762)");
 assert.equal(check().status,1,"feature without receipt");
 putReceipt(join(directory,"other.json"),207); f.commit();
 assert.equal(check().status,1,"another receipt name");
 f.git("rm","fork-features/size-exemptions/other.json");
 putReceipt(exact,208); f.put("server/new.go",208); f.commit();
 assert.equal(check().status,1,"208 lines");
 putReceipt(exact,207,"not-approved"); f.put("server/new.go",207); f.commit();
 assert.equal(check().status,1,"unrecognized approval");
 putReceipt(exact,207); f.commit();
 const accepted=check();
 assert.equal(accepted.status,0,accepted.stderr);
 assert.match(accepted.stdout,/RC-762 one-time/);
 // The workflow intentionally runs main's policy: an unmerged exception
 // cannot authorize itself through the PR's edited script.
 const stale=f.workflowCheck("","feat(github): metadata token (RC-762)");
 assert.equal(stale.status,1,"main has not received the one-time policy yet");
 f.git("restore","scripts/check-fork-size.mjs");
 f.git("update-ref","refs/remotes/origin/main","HEAD");
 f.put("server/another.go",1); f.receipt(1); f.commit();
 assert.equal(check().status,1,"merged one-time receipt cannot authorize another feature");
});

test("RC-762 waiver cannot be reissued after its original grant was reverted", (t) => {
 const f=fixture(t);
 f.put("server/existing.go",110); f.ceiling(100); f.commit();
 f.git("update-ref","refs/remotes/origin/main","HEAD");
 const path=join(f.git("rev-parse","--show-toplevel"),"fork-features/size-exemptions/rc-762-package-run-token.json");
 const receipt=()=>{ mkdirSync(dirname(path),{recursive:true}); writeFileSync(path,JSON.stringify({lines:207,approval:"01a2b7d5-336a-74b1-aded-c572c7b22951",repayment:"No committed removal"})); };
 f.put("server/new.go",207); receipt(); const grant=f.commit();
 assert.equal(f.check([],"","feat: first grant").status,0);
 f.git("update-ref","refs/remotes/origin/main","HEAD");
 f.git("revert","--no-edit",grant);
 f.git("update-ref","refs/remotes/origin/main","HEAD");
 f.put("server/new.go",207); receipt(); f.commit();
 assert.equal(f.check([],"","feat: reuse after revert").status,1);
});


test("RC-890 server grant is bounded, exact, single-use and main-policy gated", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110); f.ceiling(100);
  const cwd = f.git("rev-parse", "--show-toplevel");
  const policy = join(cwd, "scripts/check-fork-size.mjs");
  writeFileSync(policy, readFileSync(policy, "utf8").replace(/const rc890Once = docGrant [\s\S]*?docGrantPath\) === "";/, "const rc890Once = false;"));
  f.commit(); f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const directory = join(cwd, "fork-features/size-exemptions");
  const exact = join(directory, "rc-890-project-docs-server.json");
  const putReceipt = (path, lines, approval = "01a2b83f-c23d-7f3c-a991-f8a16c43e0b0") => {
    mkdirSync(directory, { recursive: true });
    writeFileSync(path, JSON.stringify({ lines, approval, repayment: "No committed removal; upstream adoption or equivalent production deletion" }));
  };
  const check = () => f.check([], "", "feat(docs): project scope (RC-890)");
  f.put("server/new.go", 750); f.commit();
  assert.equal(check().status, 1, "receipt required");
  putReceipt(join(directory, "other.json"), 750); f.commit();
  assert.equal(check().status, 1, "exact receipt name required");
  f.git("rm", "fork-features/size-exemptions/other.json");
  putReceipt(exact, 751); f.put("server/new.go", 751); f.commit();
  assert.equal(check().status, 1, "751 lines exceed the grant");
  putReceipt(exact, 750, "01a2b805-4783-7cf5-a25b-1c595ea60603"); f.put("server/new.go", 750); f.commit();
  assert.equal(check().status, 1, "old 500-line approval cannot authorize the new grant");
  putReceipt(exact, 750, "not-approved"); f.put("server/new.go", 750); f.commit();
  assert.equal(check().status, 1, "exact approval required");
  putReceipt(exact, 749); f.commit();
  assert.equal(check().status, 1, "receipt must cover measured debt");
  putReceipt(exact, 750); f.commit();
  const accepted = check();
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /RC-890 one-time/);
  assert.equal(f.workflowCheck("", "feat(docs): project scope (RC-890)").status, 1, "main must receive policy first");
  f.git("restore", "scripts/check-fork-size.mjs");
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/another.go", 1); f.receipt(1); f.commit();
  assert.equal(check().status, 1, "grant cannot authorize another PR after merge");
});

test("RC-890 server grant stays spent after reverting its receipt", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110); f.ceiling(100); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const path = join(f.git("rev-parse", "--show-toplevel"), "fork-features/size-exemptions/rc-890-project-docs-server.json");
  const receipt = () => {
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, JSON.stringify({ lines: 750, approval: "01a2b83f-c23d-7f3c-a991-f8a16c43e0b0", repayment: "No committed removal" }));
  };
  f.put("server/new.go", 750); receipt(); const grant = f.commit();
  assert.equal(f.check([], "", "feat: first grant").status, 0);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("revert", "--no-edit", grant);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/new.go", 750); receipt(); f.commit();
  assert.equal(f.check([], "", "feat: reuse after revert").status, 1);
});

test("RC-774 foundation grant is bounded, exact, single-use and main-policy gated", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110); f.ceiling(100);
  const cwd = f.git("rev-parse", "--show-toplevel");
  const policy = join(cwd, "scripts/check-fork-size.mjs");
  writeFileSync(policy, readFileSync(policy, "utf8").replace(/const rc774Once = capabilityGrant [\s\S]*?capabilityGrantPath\) === "";/, "const rc774Once = false;"));
  f.commit(); f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const directory = join(cwd, "fork-features/size-exemptions");
  const exact = join(directory, "rc-774-capability-foundation.json");
  const putReceipt = (path, lines, approval = "01a2b875-0fbb-78d7-95e5-5738b7c7eef2") => {
    mkdirSync(directory, { recursive: true });
    writeFileSync(path, JSON.stringify({ lines, approval, repayment: "No committed removal; upstream adoption or equivalent production deletion" }));
  };
  const check = () => f.check([], "", "refactor(access): capability foundation (RC-774)");
  f.put("server/new.go", 230); f.commit();
  assert.equal(check().status, 1, "receipt required");
  putReceipt(join(directory, "other.json"), 230); f.commit();
  assert.equal(check().status, 1, "exact receipt name required");
  f.git("rm", "fork-features/size-exemptions/other.json");
  putReceipt(exact, 231); f.put("server/new.go", 231); f.commit();
  assert.equal(check().status, 1, "231 lines exceed the grant");
  putReceipt(exact, 230, "not-approved"); f.put("server/new.go", 230); f.commit();
  assert.equal(check().status, 1, "exact approval required");
  putReceipt(exact, 229); f.commit();
  assert.equal(check().status, 1, "receipt must cover measured debt");
  putReceipt(exact, 230); f.commit();
  const accepted = check();
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /RC-774 one-time/);
  assert.equal(f.workflowCheck("", "refactor(access): capability foundation (RC-774)").status, 1, "main must receive policy first");
  f.git("restore", "scripts/check-fork-size.mjs");
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/another.go", 1); f.receipt(1); f.commit();
  assert.equal(check().status, 1, "grant cannot authorize another PR after merge");
});

test("RC-774 foundation grant stays spent after reverting its receipt", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110); f.ceiling(100); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const path = join(f.git("rev-parse", "--show-toplevel"), "fork-features/size-exemptions/rc-774-capability-foundation.json");
  const receipt = () => {
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, JSON.stringify({ lines: 230, approval: "01a2b875-0fbb-78d7-95e5-5738b7c7eef2", repayment: "No committed removal" }));
  };
  f.put("server/new.go", 230); receipt(); const grant = f.commit();
  assert.equal(f.check([], "", "feat: first grant").status, 0);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("revert", "--no-edit", grant);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/new.go", 230); receipt(); f.commit();
  assert.equal(f.check([], "", "feat: reuse after revert").status, 1);
});

test("RC-973 Discord grant requires the exact approval and stays spent after revert", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110); f.ceiling(100); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const path = join(f.git("rev-parse", "--show-toplevel"), "fork-features/size-exemptions/rc-973-discord-port.json");
  const approval = "01a2baed-2321-716e-85d2-5e0904c734ad";
  const title = "feat(discord): port Discord (RC-973) [squash]";
  const event = join(dirname(path), "..", "..", ".git", "event.json");
  const repo = { full_name: "cheese-work/re-multica" };
  const check = (number = 398, body = "", prTitle = title) => {
    writeFileSync(event, JSON.stringify({ pull_request: { number, base: { ref: "main", repo }, head: { repo } } }));
    return f.check([], body, prTitle, { GITHUB_EVENT_PATH: event });
  };
  const receipt = (lines, approvedBy = approval) => {
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, JSON.stringify({ lines, approval: approvedBy, repayment: "Upstream adoption" }));
  };
  f.put("server/discord.go", 3701); receipt(3701); f.commit();
  assert.equal(check().status, 1, "cap is 3700");
  f.put("server/discord.go", 3700); receipt(3700, "wrong"); f.commit();
  assert.equal(check().status, 1, "approval must match");
  receipt(3699); f.commit();
  assert.equal(check().status, 1, "receipt must cover the measured debt");
  receipt(3700); f.commit();
  assert.equal(check(398, "", "feat(discord): port Discord (RC-974) [squash]").status, 1);
  const unrelated = check(399, "Fork size exemption: security - protect an unrelated credential", "fix: credential guard");
  assert.equal(unrelated.status, 1, unrelated.stdout);
  assert.match(unrelated.stderr, /restricted to Discord port PR #398/);
  const accepted = check();
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /RC-973.*#398/);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("rm", "server/discord.go", "fork-features/size-exemptions/rc-973-discord-port.json");
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/discord.go", 3700); receipt(3700); f.commit();
  assert.equal(check().status, 1, "the receipt remains spent after revert");
});

test("RC-356 grants PR #354 at most 300 lines and stays spent after a revert", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110);
  f.ceiling(100);
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");

  const cwd = f.git("rev-parse", "--show-toplevel");
  const event = join(cwd, ".git/event.json");
  const receipt = join(cwd, "fork-features/size-exemptions/rc-356-difficulty-routing.json");
  const putReceipt = (lines, approval = "01a2bc32-0126-73b6-b182-4fe786a000a5") => {
    mkdirSync(dirname(receipt), { recursive: true });
    writeFileSync(receipt, JSON.stringify({ lines, approval, repayment: "Upstream adoption or equivalent production removal" }));
  };
  const check = (number = 354, ref = "main") => {
    writeFileSync(event, JSON.stringify({ pull_request: { number, base: { ref } } }));
    return f.check([], "", "feat(dispatch): observe deterministic run difficulty (RC-356) [squash]", { GITHUB_EVENT_PATH: event });
  };

  f.put("server/new.go", 300);
  f.commit();
  assert.equal(check().status, 1, "receipt required");
  putReceipt(300);
  const granted = f.commit();
  const accepted = check();
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /RC-356 one-time/);
  assert.equal(check(355).status, 1, "different PR");
  assert.equal(check(354, "release").status, 1, "different base");
  assert.equal(f.check([], "", "feat(dispatch): log (RC-356)", { GITHUB_EVENT_PATH: "" }).status, 1, "missing PR identity");

  putReceipt(300, "wrong");
  f.commit();
  assert.equal(check().status, 1, "wrong approval");
  putReceipt(299);
  f.commit();
  assert.equal(check().status, 1, "wrong measured debt");
  f.put("server/new.go", 301);
  putReceipt(301);
  f.commit();
  assert.equal(check().status, 1, "301 net lines");

  f.git("checkout", "--detach", granted);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("revert", "--no-edit", granted);
  f.git("rm", "server/new.go");
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  putReceipt(1);
  f.put("server/new.go", 1);
  f.commit();
  assert.equal(check().status, 1, "previously consumed receipt");
});

test("RC-1037 question card grant is exact, bounded and stays spent after revert", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110);
  f.ceiling(100);
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const cwd = f.git("rev-parse", "--show-toplevel");
  const directory = "fork-features/size-exemptions";
  const receiptPath = `${directory}/rc-1037-question-card-quality.json`;
  const title = "feat(questions): require context on decision cards (RC-1037) [squash]";
  const approval = "01a2bc0c-997d-769e-ba6d-99beeb26d47d";
  const record = (lines, approvedBy = approval, path = receiptPath) => {
    mkdirSync(join(cwd, directory), { recursive: true });
    writeFileSync(join(cwd, path), JSON.stringify({ lines, approval: approvedBy, repayment: "Upstream adoption" }));
  };
  const eventPath = join(cwd, ".git", "event.json");
  const check = (prTitle = title, number = 414) => {
    writeFileSync(eventPath, JSON.stringify({ pull_request: { number } }));
    return f.check([], "", prTitle, { GITHUB_EVENT_PATH: eventPath });
  };

  f.put("server/questions.go", 201);
  record(201);
  f.commit();
  assert.equal(check().status, 1, "201 net lines exceed the grant");
  f.put("server/questions.go", 200);
  record(200, "unapproved");
  f.commit();
  assert.equal(check().status, 1, "approval must match");
  f.git("rm", receiptPath);
  record(200, approval, `${directory}/rc-1037-other.json`);
  f.commit();
  assert.equal(check().status, 1, "receipt path must match");
  f.git("rm", `${directory}/rc-1037-other.json`);
  record(199);
  f.commit();
  assert.equal(check().status, 1, "receipt must record measured debt");
  f.git("reset", "--mixed", "origin/main");
  record(200);
  const grant = f.commit();
  assert.equal(check(title.replace("feat(questions)", "feat(other)")).status, 1);
  assert.equal(check(title.replace("RC-1037", "RC-1038")).status, 1);
  const accepted = check();
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /RC-1037 one-time/);
  assert.equal(check(title, 415).status, 1, "approval is for PR #414");
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.git("revert", "--no-edit", grant);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/questions.go", 200);
  record(200);
  f.commit();
  assert.equal(check().status, 1, "grant stays spent when its receipt is removed");
});

function rc768Fixture(t) {
  const f = fixture(t);
  f.put("server/existing.go", 110);
  f.ceiling(100);
  const cwd = f.git("rev-parse", "--show-toplevel");
  const budget = join(cwd, "fork-features/fork-size-budget.md");
  const marker = (value) => {
    mkdirSync(dirname(budget), { recursive: true });
    writeFileSync(budget, `- **Last RC-768 grant PR:** ${value}\n`);
  };
  marker("none");
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const event = join(cwd, ".git/event.json");
  const receipt = (pr, lines, overrides = {}) => {
    marker(`#${pr}`);
    const path = join(cwd, `fork-features/size-exemptions/rc-768-pr-${pr}.json`);
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, JSON.stringify({ approval: "01a2bbf6-632f-773b-bb7f-fea0665c345e",
      issue: "RC-1019", slice: "F", netLines: lines, lines, repayment: "Upstream adoption", ...overrides }));
  };
  const title = "feat(workspace-setup): copy inert drafts (RC-1019) [squash]";
  const check = (pr = 500, prTitle = title, base = "main", body = "Part of RC-768") => {
    writeFileSync(event, JSON.stringify({ pull_request: { number: pr, base: { ref: base } } }));
    return f.check([], body, prTitle, { GITHUB_EVENT_PATH: event });
  };
  return { ...f, cwd, event, receipt, title, check, marker };
}

test("RC-768 authorizes the ceiling only for a matching PR and approved slice", (t) => {
  const f = rc768Fixture(t);
  f.put("server/internal/handler/workspace_setup_stage.go", 300);
  f.receipt(500, 300, { slice: "E" }); f.commit();
  assert.match(f.check().stderr, /RC-768.*scope/);
  f.receipt(500, 300, { approval: "wrong" }); f.commit();
  assert.match(f.check().stderr, /RC-768.*approval/);
  f.receipt(500, 300); f.commit();
  assert.match(f.check(501).stderr, /RC-768.*PR number/);
  assert.match(f.check(500, "feat(workspace-setup): unrelated (RC-999) [squash]").stderr, /RC-768.*scope/);
  f.marker("none"); f.commit();
  assert.match(f.check().stderr, /RC-768.*last-grant PR marker/);
  f.marker("#500"); f.commit();
  const result = f.check();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /RC-768.*300\/3000/);
  const workflow = f.workflowCheck("Part of RC-768", f.title, { GITHUB_EVENT_PATH: f.event });
  assert.equal(workflow.status, 0, workflow.stderr);
  f.put("server/internal/handler/workspace_setup_stage.go", 301);
  f.receipt(500, 301); f.commit();
  assert.match(f.check().stderr, /RC-768.*300-line PR limit/);
});

test("RC-768 rejects an otherwise valid receipt on a non-main PR", (t) => {
  const f = rc768Fixture(t);
  f.put("server/internal/handler/workspace_setup_stage.go", 20);
  f.receipt(500, 20);
  f.commit();
  assert.equal(f.check().status, 0);
  assert.match(f.check(500, f.title, "release").stderr, /RC-768.*scope/);
});

test("RC-768 requires the parent attribution on its own line", (t) => {
  const f = rc768Fixture(t);
  f.put("server/internal/handler/workspace_setup_stage.go", 20);
  f.receipt(500, 20);
  f.commit();
  assert.equal(f.check().status, 0);
  assert.match(f.check(500, f.title, "main", "").stderr, /RC-768.*scope/);
  assert.match(f.check(500, f.title, "main", "Also Part of RC-768").stderr, /RC-768.*scope/);
});

test("RC-768 requires one immutable receipt and measures net growth separately from debt", (t) => {
  const f = rc768Fixture(t);
  // A stale fixture with headroom models a PR whose net growth exceeds new debt.
  f.put("server/existing.go", 90); f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/internal/handler/workspace_setup_stage.go", 20);
  f.receipt(500, 10); f.commit();
  assert.match(f.check().stderr, /RC-768.*net production lines/);
  f.receipt(500, 10, { netLines: 20 });
  f.receipt(501, 10); f.commit();
  assert.match(f.check().stderr, /RC-768.*one receipt/);
  f.git("rm", "fork-features/size-exemptions/rc-768-pr-501.json");
  f.marker("#500"); f.commit();
  const result = f.check();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /RC-768.*20\/3000/);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.receipt(500, 10, { netLines: 20, repayment: "Changed" }); f.commit();
  assert.match(f.check().stderr, /immutable/);
});

test("RC-768 uses current main history and spent lines survive a revert", (t) => {
  const f = rc768Fixture(t);
  const base = f.git("rev-parse", "HEAD");
  for (let pr = 500; pr < 510; pr++) {
    f.put(`server/internal/handler/workspace_setup_part_${pr}.go`, 300);
    f.receipt(pr, 300);
    const grant = f.commit();
    const result = f.check(pr);
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stdout, new RegExp(`RC-768.*${(pr - 499) * 300}/3000`));
    f.git("update-ref", "refs/remotes/origin/main", "HEAD");
    f.git("revert", "--no-edit", grant);
    const revert = f.check(pr);
    assert.equal(revert.status, 0, revert.stderr);
    f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  }
  const main = f.git("rev-parse", "HEAD");
  f.git("checkout", "--detach", base);
  f.put("server/internal/handler/workspace_setup_stage.go", 1);
  f.receipt(511, 1); f.commit();
  assert.match(f.check(511).stderr, /RC-768.*3000-line cumulative limit/);
  f.git("rm", "fork-features/size-exemptions/rc-768-pr-511.json");
  f.receipt(500, 1); f.commit();
  assert.match(f.check().stderr, /RC-768.*already spent/);
  assert.equal(f.git("rev-parse", "origin/main"), main);
});

test("two RC-768 grants checked on the same base conflict on the shared marker", (t) => {
  const f = rc768Fixture(t);
  const base = f.git("rev-parse", "HEAD");
  f.put("server/internal/handler/workspace_setup_agents.go", 10);
  f.receipt(500, 10);
  const first = f.commit();
  const firstCheck = f.check();
  assert.equal(firstCheck.status, 0, firstCheck.stderr);
  f.git("checkout", "--detach", base);
  f.put("server/internal/handler/workspace_setup_squads.go", 10);
  f.receipt(501, 10);
  const second = f.commit();
  const secondCheck = f.check(501);
  assert.equal(secondCheck.status, 0, secondCheck.stderr);
  assert.throws(() => f.git("merge-tree", "--write-tree", first, second), {
    status: 1,
    stdout: /CONFLICT .*fork-features\/fork-size-budget\.md/,
  });
});

function rc1114Fixture(t, issue = "RC-1114", limit = 1200, approval = "01a2bfdf-03f8-7ca6-9a78-198a428ef585") {
  const f = fixture(t);
  f.put("server/existing.go", 400);
  f.ceiling(390);
  const cwd = f.git("rev-parse", "--show-toplevel");
  const budget = join(cwd, "fork-features/fork-size-budget.md");
  const marker = (value) => {
    mkdirSync(dirname(budget), { recursive: true });
    writeFileSync(budget, `- **Last ${issue} grant PR:** ${value}\n`);
  };
  marker("none");
  const base = f.commit();
  f.git("update-ref", "refs/remotes/origin/main", base);
  const event = join(cwd, ".git/event.json");
  const title = issue === "RC-1114" ? "feat(access): add role definitions (RC-1114) [squash]" : `feat(connections): add models (${issue}) [squash]`;
  const repo = "cheese-work/re-multica";
  const receiptPath = pr => `fork-features/size-exemptions/${issue.toLowerCase()}-pr-${pr}.json`;
  const receipt = (pr, lines, overrides = {}) => {
    marker(`#${pr}`);
    const path = join(cwd, receiptPath(pr));
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, JSON.stringify({ approval,
      lines, netLines: lines, repayment: "Upstream adoption", ...overrides }));
  };
  const check = ({ number = 500, ref = "main", headRepo = repo, prTitle = title, total = 300,
    workflow = false } = {}) => {
    writeFileSync(event, JSON.stringify({ pull_request: { number, base: { ref, repo: { full_name: repo } },
      head: { repo: { full_name: headRepo } } } }));
    const body = `${issue} grant used: ${total}/${limit} net production lines`;
    const env = { GITHUB_EVENT_PATH: event };
    return workflow ? f.workflowCheck(body, prTitle, env) : f.check([], body, prTitle, env);
  };
  return { ...f, base, marker, receipt, receiptPath, check };
}

test("RC-1153 workflow uses the approved cumulative grant and rejects out-of-scope spending", (t) => {
  const f = rc1114Fixture(t, "RC-1153", 480, "01a2c4b9-9702-7752-baf8-1524c16e1947");
  f.put("server/models.go", 300);
  f.receipt(500, 300);
  f.commit();
  const pass = f.check({ workflow: true });
  assert.equal(pass.status, 0, pass.stderr);
  assert.match(f.check({ prTitle: "feat(runtime): unrelated (RC-1153) [squash]" }).stderr, /RC-1153.*scope/);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/settings.go", 181);
  f.receipt(501, 181);
  f.commit();
  assert.match(f.check({ number: 501, total: 481 }).stderr, /RC-1153.*480-line cumulative limit/);
});

test("RC-1114 applies the main policy to an exact receipt and caps changed production lines", (t) => {
  const f = rc1114Fixture(t);
  f.put("server/roles.go", 300);
  f.commit();
  assert.equal(f.check().status, 1, "receipt required");
  f.receipt(500, 300);
  f.commit();
  const pass = f.check({ workflow: true });
  assert.equal(pass.status, 0, pass.stderr);
  assert.match(pass.stdout, /RC-1114.*300\/1200/);
  f.git("restore", "scripts/check-fork-size.mjs");
  assert.match(f.check({ number: 501 }).stderr, /RC-1114.*PR number/);
  assert.match(f.check({ ref: "release" }).stderr, /RC-1114.*scope/);
  assert.match(f.check({ headRepo: "other/re-multica" }).stderr, /RC-1114.*scope/);
  assert.match(f.check({ prTitle: "feat(access): unrelated (RC-999) [squash]" }).stderr, /RC-1114.*scope/);
  assert.match(f.check({ total: 301 }).stderr, /RC-1114.*description/);
  f.receipt(500, 300, { approval: "wrong" });
  f.commit();
  assert.match(f.check().stderr, /RC-1114.*approval/);
  f.receipt(500, 299, { netLines: 300 });
  f.commit();
  assert.match(f.check().stderr, /RC-1114.*measured net growth and new debt/);
  f.receipt(500, 300);
  f.marker("none");
  f.commit();
  assert.match(f.check().stderr, /RC-1114.*last-grant PR marker/);
  f.receipt(500, 299);
  f.put("server/existing.go", 399);
  f.commit();
  assert.match(f.check({ total: 299 }).stderr, /RC-1114.*300 changed production lines/);
});

test("RC-1114 counts merged and reverted receipts against the same 1200-line cap", (t) => {
  const f = rc1114Fixture(t);
  for (let number = 500; number < 504; number++) {
    f.put(`server/roles-${number}.go`, 300);
    f.receipt(number, 300);
    const grant = f.commit();
    const result = f.check({ number, total: (number - 499) * 300 });
    assert.equal(result.status, 0, result.stderr);
    f.git("update-ref", "refs/remotes/origin/main", grant);
    if (number === 500) {
      f.git("revert", "--no-edit", grant);
      assert.equal(f.check().status, 0, "the revert repays outstanding debt");
      f.git("update-ref", "refs/remotes/origin/main", "HEAD");
      f.put("server/roles-500.go", 300);
      f.receipt(500, 300);
      f.commit();
      assert.match(f.check({ total: 600 }).stderr, /RC-1114.*already spent/);
      f.git("checkout", "--detach", "origin/main");
    }
  }
  f.git("checkout", "--detach", f.base);
  f.put("server/next-role.go", 1);
  f.receipt(504, 1);
  f.commit();
  assert.match(f.check({ number: 504, total: 1201 }).stderr, /RC-1114.*1200-line cumulative limit/);
});

test("RC-1114 grants conflict on the shared marker and unused capacity expires when closed", (t) => {
  const f = rc1114Fixture(t);
  f.put("server/first-role.go", 10);
  f.receipt(500, 10);
  const first = f.commit();
  assert.equal(f.check({ total: 10 }).status, 0);
  f.git("checkout", "--detach", f.base);
  f.put("server/second-role.go", 10);
  f.receipt(501, 10);
  const second = f.commit();
  assert.equal(f.check({ number: 501, total: 10 }).status, 0);
  assert.throws(() => f.git("merge-tree", "--write-tree", first, second), {
    status: 1,
    stdout: /CONFLICT .*fork-features\/fork-size-budget\.md/,
  });

  f.git("checkout", "--detach", f.base);
  f.marker("closed");
  const closed = f.commit();
  f.git("update-ref", "refs/remotes/origin/main", closed);
  f.git("checkout", "--detach", second);
  assert.match(f.check({ number: 501, total: 10 }).stderr, /RC-1114.*closed/);
});

test("RC-1058 allows one matching Pull requests PR to add at most 1,000 production lines", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110);
  f.ceiling(100);
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const cwd = f.git("rev-parse", "--show-toplevel");
  const directory = "fork-features/size-exemptions";
  const receiptPath = join(cwd, directory, "rc-1058-pull-requests.json");
  const title = "feat(pull-requests): list linked PRs (RC-1058) [squash]";
  const approval = "01a2bc3c-2ce0-74f2-a9de-23d8ed99280d";
  const receipt = (lines, overrides = {}) => {
    mkdirSync(join(cwd, directory), { recursive: true });
    writeFileSync(receiptPath, JSON.stringify({ lines, approval, pr: 500, repayment: "Upstream adoption", ...overrides }));
  };
  const eventPath = join(cwd, ".git", "event.json");
  const check = (prTitle = title, number = 500, ref = "main") => {
    writeFileSync(eventPath, JSON.stringify({ pull_request: { number, base: { ref } } }));
    return f.check([], "", prTitle, { GITHUB_EVENT_PATH: eventPath });
  };

  f.put("server/pull_requests.go", 1000);
  receipt(1000);
  const grant = f.commit();
  const accepted = check();
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /RC-1058 one-time/);
  const workflow = f.workflowCheck("", title, { GITHUB_EVENT_PATH: eventPath });
  assert.equal(workflow.status, 0, workflow.stderr);

  assert.equal(check(title.replace("feat(pull-requests)", "feat(other)")).status, 1);
  assert.equal(check(title.replace("RC-1058", "RC-1059")).status, 1);
  assert.equal(check(title, 501).status, 1);
  assert.equal(check(title, 500, "release").status, 1);
  assert.equal(f.check([], "", title).status, 1);

  receipt(1000, { approval: "wrong" });
  f.commit();
  assert.equal(check().status, 1, "approval must match");
  receipt(999);
  f.commit();
  assert.equal(check().status, 1, "receipt must record measured debt");
  f.receipt(1);
  f.commit();
  assert.equal(check().status, 1, "the grant must be the only new receipt");
  f.git("rm", "fork-features/size-exemptions/test.json");
  f.put("server/pull_requests.go", 1001);
  receipt(1001);
  f.commit();
  assert.equal(check().status, 1, "1,001 net lines exceed the grant");

  f.git("checkout", "--detach", "origin/main");
  f.put("server/pull_requests_alt.go", 1000);
  receipt(1000, { pr: 501 });
  const concurrent = f.commit();
  assert.equal(check(title, 501).status, 0);
  assert.throws(() => f.git("merge-tree", "--write-tree", grant, concurrent), {
    status: 1,
    stdout: /CONFLICT .*rc-1058-pull-requests\.json/,
  });

  f.git("checkout", "--detach", grant);
  f.git("update-ref", "refs/remotes/origin/main", grant);
  f.git("revert", "--no-edit", grant);
  assert.equal(check().status, 0, "reverting the feature repays its debt");
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/pull_requests.go", 1000);
  receipt(1000, { pr: 501 });
  f.commit();
  assert.equal(check(title, 501).status, 1, "reverting the feature does not refund the grant");
});

test("RC-661 grants up to 300 net production lines once, only to dashboard PR #235", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110);
  f.ceiling(100);
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const cwd = f.git("rev-parse", "--show-toplevel");
  const directory = join(cwd, "fork-features/size-exemptions");
  const title = "feat(dashboards): add a workspace page (RC-661) [squash]";
  const approval = "01a2bc4a-df99-77ba-9fdc-3093b6d807bf";
  const receipt = (lines, approvedBy = approval) => {
    mkdirSync(directory, { recursive: true });
    writeFileSync(join(directory, "rc-661-workspace-dashboard.json"), JSON.stringify({
      lines, approval: approvedBy, repayment: "Retire the fork compiler after upstream adoption",
    }));
  };
  const eventPath = join(cwd, ".git", "event.json");
  const check = (prTitle = title, number = 235, ref = "main") => {
    writeFileSync(eventPath, JSON.stringify({ pull_request: { number, base: { ref } } }));
    return f.workflowCheck("", prTitle, { GITHUB_EVENT_PATH: eventPath });
  };

  f.put("server/dashboard.go", 300);
  receipt(300);
  const grant = f.commit();
  const accepted = check();
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /RC-661 one-time/);
  assert.equal(check(title, 236).status, 1);
  assert.equal(check(title, 235, "release").status, 1);
  assert.equal(check(title.replace("RC-661", "RC-662")).status, 1);
  assert.equal(check(title.replace("feat(dashboards)", "feat(other)")).status, 1);
  assert.equal(f.check([], "", title, { GITHUB_EVENT_PATH: "" }).status, 1);

  receipt(300, "unapproved");
  f.commit();
  assert.equal(check().status, 1, "approval must match");
  receipt(299);
  f.commit();
  assert.equal(check().status, 1, "receipt must record the measured increase");
  f.put("server/dashboard.go", 301);
  receipt(301);
  f.commit();
  assert.equal(check().status, 1, "301 net lines exceed the grant");

  f.git("checkout", "--detach", grant);
  f.git("update-ref", "refs/remotes/origin/main", grant);
  assert.equal(check().status, 0, "merged receipts do not need a new grant");
  f.git("revert", "--no-edit", grant);
  assert.equal(check().status, 0, "reverting the feature repays the debt");
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/dashboard.go", 300);
  receipt(300);
  f.commit();
  assert.equal(check().status, 1, "the grant stays spent after a revert");
});

const singlePRGrants = [
  {
    issue: "RC-1151", name: "rc-1151-comment-run-lock", pr: 1001, max: 300, scope: "comments",
    branch: "agent/devpool/rc-1151-comment-run-lock",
    summary: "lock comments after their run ends", approval: "01a2c508-73f3-7011-8843-8410a9d0b350",
  },
  {
    issue: "RC-1297", name: "rc-1297-comment-verification", pr: 801, max: 500, scope: "comments",
    branch: "agent/devpool/rc-1297-comment-verification",
    summary: "independently verify shell blocks", approval: "01a2c52e-618b-7cf4-9194-2c00429aa99a",
  },
  {
    issue: "RC-1053", name: "rc-1053-workspace-stop", pr: 585, max: 250, scope: "access",
    summary: "enforce workspace Stop on the server", approval: "01a2c4c2-768e-7038-a152-5a03b155224c",
  },
  {
    issue: "RC-1141", name: "rc-1141-vault-projects", pr: 478, max: 100, scope: "access",
    summary: "list explicit vault project memberships", approval: "01a2bffd-a84f-735a-b7aa-f79979f7b305",
  },
  {
    issue: "RC-166", name: "rc-166-issue-metadata", pr: 491, max: 150, scope: "issues",
    summary: "bound issue metadata and validate pointers", approval: "01a2c0eb-ae2a-7cf3-8179-47f5dd268cd8",
  },
  {
    issue: "RC-1228", name: "rc-1228-review-admission", pr: 601, max: 450, scope: "review",
    branch: "agent/devpool/rc-1228-review-admission",
    summary: "gate agent reviews on green CI", approval: "01a2c4c0-12af-7cc9-8736-88ee52892fd1",
  },
];
for (const { issue, name, pr, max, scope, branch, summary, approval } of singlePRGrants) {
  test(`${issue} grants at most ${max} net production lines once, only to the designated PR`, (t) => {
    const f = fixture(t);
    f.put("server/existing.go", 110);
    f.ceiling(100);
    f.commit();
    f.git("update-ref", "refs/remotes/origin/main", "HEAD");
    const cwd = f.git("rev-parse", "--show-toplevel");
    const path = `fork-features/size-exemptions/${name}.json`;
    const title = `feat(${scope}): ${summary} (${issue}) [squash]`;
    const repo = "cheese-work/re-multica";
    const event = join(cwd, ".git", "event.json");
    const receipt = (lines, fields = {}) => {
      mkdirSync(dirname(join(cwd, path)), { recursive: true });
      writeFileSync(join(cwd, path), JSON.stringify({ lines, approval, repayment: "Upstream adoption",
        ...(branch ? { pr } : {}), ...fields }));
    };
    const check = ({ number = pr, ref = "main", headRef = branch, baseRepo = repo, headRepo = repo,
      prTitle = title, body = "", workflow = false } = {}) => {
      writeFileSync(event, JSON.stringify({ pull_request: { number, base: { ref, repo: { full_name: baseRepo } },
        head: { ref: headRef, repo: { full_name: headRepo } } } }));
      const env = { GITHUB_EVENT_PATH: event };
      return workflow ? f.workflowCheck(body, prTitle, env) : f.check([], body, prTitle, env);
    };

    f.put("server/feature.go", max);
    f.commit();
    assert.equal(check().status, 1, "receipt required");
    f.git("checkout", "--detach", "origin/main");
    f.put("server/feature.go", max);
    receipt(max);
    const grant = f.commit();
    const passed = check({ workflow: true });
    assert.equal(passed.status, 0, passed.stderr);
    assert.match(passed.stdout, new RegExp(`${issue} one-time`));
    f.git("restore", "scripts/check-fork-size.mjs");
    if (issue === "RC-1297") {
      f.put("server/existing.go", 109);
      receipt(max - 1);
      f.commit();
      assert.match(check({ workflow: true }).stderr, /maximum of 500 changed production lines/);
      f.git("checkout", "--detach", grant);
    }

    for (const mismatch of [{ number: pr + 1 }, { ref: "release" }, { baseRepo: "other/re-multica" },
      { headRepo: "other/re-multica" }, { prTitle: "feat(access): other feature (RC-999) [squash]" },
      { number: pr + 1, prTitle: "fix: unrelated", body: "Fork size exemption: fix - unrelated regression" }]) {
      assert.match(check(mismatch).stderr, new RegExp(`${issue} grant is restricted`));
    }
    assert.match(f.check([], "", title).stderr, new RegExp(`${issue} grant is restricted`));
    if (branch) {
      assert.match(check({ headRef: "agent/devpool/other" }).stderr, /grant is restricted/);
      assert.match(check({ number: null }).stderr, /grant is restricted/);
      f.receipt(1);
      f.commit();
      assert.match(check().stderr, /requires one approved receipt/);
      f.git("checkout", "--detach", grant);
      receipt(max, { repayment: "Edited after merge" });
      f.commit();
      f.git("update-ref", "refs/remotes/origin/main", grant);
      assert.match(check().stderr, /debt receipt is immutable/);
      f.git("update-ref", "refs/remotes/origin/main", `${grant}^`);
      f.git("checkout", "--detach", grant);
    }
    for (const [size, lines, fields] of [[max + 1, max + 1, {}], [max, max - 1, {}], [max, max, { approval: "unapproved" }]]) {
      f.put("server/feature.go", size);
      receipt(lines, fields);
      f.commit();
      assert.match(check().stderr, new RegExp(`${issue} requires one approved receipt`));
    }
    f.git("mv", path, "fork-features/size-exemptions/other.json");
    writeFileSync(join(cwd, "fork-features/size-exemptions/other.json"), JSON.stringify({
      lines: max, approval, repayment: "Upstream adoption",
    }));
    f.commit();
    assert.match(check().stderr, new RegExp(`${issue} grant is restricted`));
    writeFileSync(join(cwd, "fork-features/size-exemptions/other.json"), JSON.stringify({
      lines: max, repayment: "Upstream adoption",
    }));
    f.commit();
    const fix = check({ number: pr + 1, prTitle: "fix: unrelated regression",
      body: "Fork size exemption: fix - unrelated regression" });
    assert.equal(fix.status, 0, fix.stderr);

    f.git("checkout", "--detach", grant);
    f.git("update-ref", "refs/remotes/origin/main", grant);
    f.git("revert", "--no-edit", grant);
    const reverted = check();
    assert.equal(reverted.status, 0, reverted.stderr);
    f.git("update-ref", "refs/remotes/origin/main", "HEAD");
    f.put("server/feature.go", 65);
    receipt(65);
    f.commit();
    assert.match(check().stderr, new RegExp(`${issue} grant is already spent`));
  });
}

test("RC-422 grants up to 3,000 net production lines once to the Slice 1 PR", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110);
  f.ceiling(100);
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const cwd = f.git("rev-parse", "--show-toplevel");
  const directory = "fork-features/size-exemptions";
  const path = `${directory}/rc-422-model-connections-slice-1.json`;
  const title = "feat(connections): add model connections for Claude runs (RC-422) [squash]";
  const approval = "01a2bc52-e66c-76f2-a2e0-b9b5be84e93e";
  const head = { ref: "agent/devpool/rc-422-model-connections-slice-1", repo: { full_name: "cheese-work/re-multica" } };
  const pr = { number: 500, base: { ref: "main" }, head };
  const receipt = (lines, fields = {}, receiptPath = path) => {
    mkdirSync(join(cwd, directory), { recursive: true });
    writeFileSync(join(cwd, receiptPath), JSON.stringify({ lines, approval, pr: 500, repayment: "Upstream adoption", ...fields }));
  };
  const eventPath = join(cwd, ".git", "event.json");
  const check = ({ prTitle = title, event = pr, body = "" } = {}) => {
    writeFileSync(eventPath, JSON.stringify({ pull_request: event }));
    return f.check([], body, prTitle, { GITHUB_EVENT_PATH: eventPath });
  };

  f.put("server/connections.go", 3000);
  receipt(3000);
  const grant = f.commit();
  const accepted = check();
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /RC-422 one-time/);
  assert.equal(f.workflowCheck("", title, { GITHUB_EVENT_PATH: eventPath }).status, 0, "main policy applies");
  f.git("restore", "scripts/check-fork-size.mjs");
  assert.equal(check({ prTitle: "feat(connections): add Codex support (RC-422) [squash]" }).status, 1);
  assert.equal(check({ event: { ...pr, base: { ref: "release" } } }).status, 1);
  assert.equal(check({ event: { ...pr, number: 501 } }).status, 1);
  assert.equal(check({ event: { ...pr, head: { ...head, ref: "other-branch" } } }).status, 1);
  assert.equal(check({ event: { ...pr, head: { ...head, repo: { full_name: "fork/re-multica" } } } }).status, 1);
  assert.equal(f.check([], "", title, { GITHUB_EVENT_PATH: "" }).status, 1);

  receipt(3000, { approval: "unapproved" });
  f.commit();
  assert.equal(check().status, 1, "approval must match");
  receipt(2999);
  f.commit();
  assert.equal(check().status, 1, "receipt must record the measured debt");
  receipt(2999);
  f.receipt(1);
  f.commit();
  assert.equal(check().status, 1, "cannot split the grant across receipts");
  f.git("rm", `${directory}/test.json`, path);
  const wrongPath = `${directory}/rc-422-other.json`;
  receipt(3000, {}, wrongPath);
  f.commit();
  assert.equal(check().status, 1, "receipt path must match");
  f.git("rm", wrongPath);
  f.put("server/connections.go", 3001);
  receipt(3001);
  f.commit();
  assert.equal(check({ body: "Fork size exemption: security - covers different code" }).status, 1, "reserved receipt cannot bypass its cap");
  f.git("rm", path);
  f.receipt(3001);
  f.commit();
  assert.equal(check({ body: "Fork size exemption: security - covers different code" }).status, 1, "Slice 1 must use its reserved receipt");

  f.git("checkout", "--detach", grant);
  f.git("update-ref", "refs/remotes/origin/main", grant);
  assert.equal(check().status, 0, "merged receipt does not require a new grant");
  f.git("revert", "--no-edit", grant);
  assert.equal(check().status, 0, "reverting repays the receipt");
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/connections.go", 3000);
  receipt(3000);
  f.commit();
  assert.match(check().stderr, /RC-422 grant is already spent/);
});

test("RC-719 grants up to 300 lines each, once for #441 and once for the run-history PR", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110);
  f.ceiling(100);
  const main = f.commit();
  f.git("update-ref", "refs/remotes/origin/main", main);

  const cwd = f.git("rev-parse", "--show-toplevel");
  const directory = "fork-features/size-exemptions";
  const visibilityPath = `${directory}/rc-719-sandbox-visibility.json`;
  const historyPath = `${directory}/rc-719-run-history.json`;
  const visibilityTitle = "feat(runtimes): show sandbox state (RC-719) [squash]";
  const historyTitle = "feat(runtimes): show sandbox launch history (RC-719) [squash]";
  const repo = { full_name: "cheese-work/re-multica" };
  const visibility = { number: 441, base: { ref: "main", repo }, head: { repo } };
  const history = { ...visibility, number: 505, head: { repo, ref: "agent/devpool/rc-719-run-history" } };
  const eventPath = join(cwd, ".git", "event.json");
  const receipt = (path, pr, lines, extra = {}) => {
    mkdirSync(join(cwd, directory), { recursive: true });
    writeFileSync(join(cwd, path), JSON.stringify({
      approval: "01a2bd62-8615-7472-bfb4-41f0714d0cba", pr, lines, repayment: "Upstream adoption", ...extra,
    }));
  };
  const check = (pr, title) => {
    writeFileSync(eventPath, JSON.stringify({ pull_request: pr }));
    return f.workflowCheck("", title, { GITHUB_EVENT_PATH: eventPath });
  };

  f.put("server/sandbox.go", 300);
  receipt(visibilityPath, 441, 300);
  const visibilityCommit = f.commit();
  const visibilityResult = check(visibility, visibilityTitle);
  assert.equal(visibilityResult.status, 0, visibilityResult.stderr);
  assert.match(visibilityResult.stdout, /RC-719.*one-time/);
  assert.equal(check({ ...visibility, number: 442 }, visibilityTitle).status, 1);
  assert.equal(check(visibility, visibilityTitle.replace("RC-719", "RC-720")).status, 1);
  assert.equal(check({ ...visibility, base: { ...visibility.base, ref: "release" } }, visibilityTitle).status, 1);
  assert.equal(f.check([], "", visibilityTitle).status, 1);

  f.git("update-ref", "refs/remotes/origin/main", visibilityCommit);
  f.put("server/sandbox_history.go", 300);
  receipt(historyPath, 505, 300);
  const historyCommit = f.commit();
  const historyResult = check(history, historyTitle);
  assert.equal(historyResult.status, 0, historyResult.stderr);
  assert.equal(check({ ...history, head: { ...history.head, ref: "wrong-branch" } }, historyTitle).status, 1);
  assert.equal(check({ ...history, head: { ...history.head, repo: { full_name: "elsewhere/re-multica" } } }, historyTitle).status, 1);
  assert.equal(check({ ...history, number: 441 }, historyTitle).status, 1);

  for (const [lines, extra] of [[300, { approval: "wrong" }], [299, {}], [300, { pr: 506 }]]) {
    receipt(historyPath, 505, lines, extra);
    f.commit();
    assert.equal(check(history, historyTitle).status, 1);
  }
  f.put("server/sandbox_history.go", 301);
  receipt(historyPath, 505, 301);
  f.commit();
  assert.equal(check(history, historyTitle).status, 1);
  f.put("server/sandbox_history.go", 300);
  f.ceiling(99);
  receipt(historyPath, 505, 301);
  f.commit();
  assert.equal(check(history, historyTitle).status, 1, "the grant cannot change the ceiling");

  f.git("checkout", "--detach", visibilityCommit);
  f.git("update-ref", "refs/remotes/origin/main", main);
  receipt(historyPath, 505, 300);
  f.commit();
  assert.equal(check(visibility, visibilityTitle).status, 1, "one PR cannot spend both grants");

  for (const [grant, path, file, pr, title] of [
    [visibilityCommit, visibilityPath, "server/sandbox.go", visibility, visibilityTitle],
    [historyCommit, historyPath, "server/sandbox_history.go", history, historyTitle],
  ]) {
    f.git("checkout", "--detach", grant);
    f.git("update-ref", "refs/remotes/origin/main", grant);
    f.git("revert", "--no-edit", grant);
    assert.equal(check(pr, title).status, 0, "a revert can repay its debt");
    f.git("update-ref", "refs/remotes/origin/main", "HEAD");
    f.put(file, 300);
    receipt(path, pr.number, 300);
    f.commit();
    const result = check(pr, title);
    assert.equal(result.status, 1);
    assert.match(result.stderr, /already spent/);
  }
});

test("RC-971 grants up to 21 net production lines once, only to PR #393", (t) => {
  const f = fixture(t);
  f.put("server/existing.go", 110);
  f.ceiling(100);
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  const cwd = f.git("rev-parse", "--show-toplevel");
  const path = "fork-features/size-exemptions/rc-971-simbox-guard.json";
  const title = "feat(guards): refuse simbox on Linux task runs (RC-971) [squash]";
  const approval = "01a2bd7b-c01a-731c-a46b-bc14c0aa12cb";
  const receipt = (lines, fields = {}) => {
    mkdirSync(join(cwd, "fork-features/size-exemptions"), { recursive: true });
    writeFileSync(join(cwd, path), JSON.stringify({ lines, approval, repayment: "Upstream adoption", ...fields }));
  };
  const eventPath = join(cwd, ".git", "event.json");
  const check = ({ prTitle = title, number = 393, ref = "main", description = "" } = {}) => {
    writeFileSync(eventPath, JSON.stringify({ pull_request: { number, base: { ref } } }));
    return f.check([], description, prTitle, { GITHUB_EVENT_PATH: eventPath });
  };

  f.put("server/guard.go", 21);
  receipt(21);
  const grant = f.commit();
  const accepted = check();
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /RC-971 one-time/);
  assert.equal(f.workflowCheck("", title, { GITHUB_EVENT_PATH: eventPath }).status, 0, "main policy applies");
  f.git("restore", "scripts/check-fork-size.mjs");
  assert.equal(check({ number: 394 }).status, 1, "another PR");
  assert.equal(check({ ref: "release" }).status, 1, "another base");
  assert.equal(check({ prTitle: "feat(guards): another change (RC-972) [squash]" }).status, 1, "another issue");

  // An unrelated fix with its own valid exemption must not spend the reserved receipt.
  const fix = { prTitle: "fix: repair a real break", number: 394, description: "Fork size exemption: fix - a real break" };
  const reserved = check(fix);
  assert.equal(reserved.status, 1, "a fix exemption cannot carry the reserved receipt");
  assert.match(reserved.stderr, /RC-971 grant is restricted/);
  f.git("mv", path, "fork-features/size-exemptions/fix.json");
  f.commit();
  const own = check(fix);
  assert.equal(own.status, 0, own.stderr);
  f.git("checkout", "--detach", grant);

  receipt(21, { approval: "unapproved" });
  f.commit();
  assert.equal(check().status, 1, "approval must match");
  f.put("server/guard.go", 22);
  receipt(22);
  f.commit();
  assert.equal(check().status, 1, "22 net lines exceed the grant");

  f.git("checkout", "--detach", grant);
  f.git("update-ref", "refs/remotes/origin/main", grant);
  f.git("revert", "--no-edit", grant);
  assert.equal(check().status, 0, "reverting repays the receipt");
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.put("server/guard.go", 21);
  receipt(21);
  f.commit();
  assert.equal(check().status, 1, "the grant stays spent after a revert");
});

function accessPoolFixture(t) {
  const f = fixture(t);
  const cwd = f.git("rev-parse", "--show-toplevel");
  const budget = "fork-features/fork-size-budget.md";
  const dir = "fork-features/size-exemptions";
  const marker = (value) => writeFileSync(join(cwd, budget), `- **Last RC-773 grant PR:** ${value}\n`);
  mkdirSync(dirname(join(cwd, budget)), { recursive: true });
  f.put("server/existing.go", 110);
  f.ceiling(100);
  marker("none");
  f.commit();
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");

  const add = (number, lines, { updateMarker = true, fields = {} } = {}) => {
    mkdirSync(join(cwd, dir), { recursive: true });
    f.put(`server/access-${number}.go`, lines);
    writeFileSync(join(cwd, dir, `rc-773-pr-${number}.json`), JSON.stringify({
      approval: "01a2c52f-83c5-7f32-8c19-8d2dd75c64d9",
      issue: "RC-1189", lines, netLines: lines, repayment: "Upstream adoption", ...fields,
    }));
    if (updateMarker) marker(`#${number}`);
    return f.commit();
  };
  const eventPath = join(cwd, ".git", "event.json");
  const repo = { full_name: "cheese-work/re-multica" };
  const check = (number, body = "Part of RC-773") => {
    writeFileSync(eventPath, JSON.stringify({ pull_request: { number, base: { ref: "main", repo }, head: { repo } } }));
    return f.workflowCheck(body, "feat(runtime): record provenance (RC-1189) [squash]", { GITHUB_EVENT_PATH: eventPath });
  };
  return { ...f, add, check };
}

test("RC-773 rejects a 301-line receipt even with another exemption", (t) => {
  const f = accessPoolFixture(t);
  f.add(515, 301);
  const result = f.check(515, "Part of RC-773\nFork size exemption: security - fixture");
  assert.equal(result.status, 1);
  assert.match(result.stderr, /RC-773.*300-line PR limit/);
});

test("RC-773 charges merged and reverted receipts against the shared 1500-line limit", (t) => {
  const f = accessPoolFixture(t);
  for (let number = 510; number <= 514; number++) {
    const grant = f.add(number, number === 514 ? 299 : 300);
    f.git("update-ref", "refs/remotes/origin/main", grant);
  }
  const main = f.git("rev-parse", "HEAD");
  f.add(515, 1);
  const accepted = f.check(515);
  assert.equal(accepted.status, 0, accepted.stderr);
  assert.match(accepted.stdout, /1500\/1500/);
  f.git("checkout", "--detach", main);
  f.git("revert", "--no-edit", main);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.add(516, 2);
  const exceeded = f.check(516);
  assert.equal(exceeded.status, 1);
  assert.match(exceeded.stderr, /RC-773.*1500-line cumulative limit \(1499 already spent\)/);
});

test("RC-773 refuses a receipt reused after repayment", (t) => {
  const f = accessPoolFixture(t);
  const grant = f.add(515, 202);
  f.git("update-ref", "refs/remotes/origin/main", grant);
  f.git("revert", "--no-edit", grant);
  f.git("update-ref", "refs/remotes/origin/main", "HEAD");
  f.add(515, 202);
  const result = f.check(515);
  assert.equal(result.status, 1);
  assert.match(result.stderr, /RC-773 receipt was already spent/);
});

test("RC-773 requires the approval, matching PR and current shared marker", (t) => {
  const f = accessPoolFixture(t);
  f.add(515, 202, { fields: { approval: "other" } });
  assert.match(f.check(515).stderr, /requires the exact approval/);
  f.git("checkout", "--detach", "origin/main");
  f.add(515, 202);
  assert.match(f.check(516).stderr, /must match the GitHub PR number/);
  const current = f.git("rev-parse", "HEAD");
  f.git("update-ref", "refs/remotes/origin/main", current);
  f.add(516, 202, { updateMarker: false });
  assert.match(f.check(516).stderr, /update the shared last-grant PR marker/);
});

test("RC-773 requires the latest marker to survive a repayment", (t) => {
  const f = accessPoolFixture(t);
  const grant = f.add(515, 202);
  f.git("update-ref", "refs/remotes/origin/main", grant);
  f.git("revert", "--no-edit", grant);
  const reverted = f.check(516);
  assert.equal(reverted.status, 1);
  assert.match(reverted.stderr, /cannot change the last-grant PR marker without a grant/);

  f.git("restore", "--source", grant, "--", "fork-features/fork-size-budget.md");
  f.commit();
  const repayment = f.check(516);
  assert.equal(repayment.status, 0, repayment.stderr);
});

test("RC-773 charges the largest receipt recorded across rebased commits", (t) => {
  const f = accessPoolFixture(t);
  f.add(510, 1);
  const main = f.add(510, 300);
  f.git("update-ref", "refs/remotes/origin/main", main);
  f.add(515, 10);
  const result = f.check(515);
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /310\/1500/);
});
