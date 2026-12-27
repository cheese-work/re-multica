import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { chmodSync, mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const script = fileURLToPath(new URL("./check-open-pr-overlap.mjs", import.meta.url));

const pull = (number, headRefName, paths, extra) => ({
  number,
  title: `feat: sample ${number} (RC-${number})`,
  headRefName,
  headRefOid: String(number).padStart(40, "0"),
  isCrossRepository: false,
  changedFiles: paths.length,
  files: paths.map((path) => ({ path })),
  ...extra,
});

// A checkout on branch "mine", one commit ahead of main, and a
// fake gh that prints the given pull requests.
function setup(t, pulls) {
  const root = mkdtempSync(join(tmpdir(), "open-pr-overlap-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("GIT_")));
  const git = (...args) => execFileSync("git", ["-c", "user.name=t", "-c", "user.email=t@example.com", ...args], { cwd: root, env });
  const write = (path, body) => {
    mkdirSync(join(root, path, ".."), { recursive: true });
    writeFileSync(join(root, path), body);
  };
  git("init", "-q", "-b", "main");
  write("src/committed.ts", "1\n");
  write("src/dirty.ts", "1\n");
  git("add", "-A");
  git("commit", "-qm", "base");
  git("switch", "-qc", "mine");
  write("src/committed.ts", "2\n");
  git("commit", "-qam", "change");
  write("src/dirty.ts", "2\n");
  write("src/new/untracked.ts", "1\n");
  const gh = join(tmpdir(), `${root.split("/").at(-1)}-gh`);
  writeFileSync(gh, `#!/usr/bin/env node\n${typeof pulls === "string" ? pulls : `console.log(${JSON.stringify(JSON.stringify(pulls))})`}\n`);
  chmodSync(gh, 0o755);
  t.after(() => rmSync(gh, { force: true }));
  const run = (args = [], cwd = root, extra = {}) =>
    spawnSync(process.execPath, [script, "--base", "main", ...args], { cwd, env: { ...env, MULTICA_GH_PATH: gh, ...extra }, encoding: "utf8" });
  return Object.assign(run, { root });
}

test("warns for committed, uncommitted and untracked files, from a subfolder", (t) => {
  const run = setup(t, [
    pull(1, "a", ["src/committed.ts"]),
    pull(2, "b", ["src/dirty.ts", "src/other.ts"]),
    pull(3, "c", ["src/new/untracked.ts"]),
    pull(4, "d", ["src/other.ts"]),
  ]);
  const result = run([], join(run.root, "src"));
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /#1 .*sample 1.*\ba\b[\s\S]*src\/committed\.ts/);
  assert.match(result.stdout, /#2 [\s\S]*src\/dirty\.ts/);
  assert.match(result.stdout, /#3 [\s\S]*src\/new\/untracked\.ts/);
  assert.doesNotMatch(result.stdout, /#4|src\/other\.ts/);
});

test("takes paths and folders, and skips files every change touches", (t) => {
  const run = setup(t, [pull(1, "a", ["pkg/x/a.go", "pkg/x/a_test.go", "docs/a.md"]), pull(2, "b", ["pkg/xy/b.go"])]);
  const result = run(["pkg/x/", "docs/a.md"]);
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /#1 [\s\S]*pkg\/x\/a\.go/);
  assert.doesNotMatch(result.stdout, /#2|a_test|a\.md/);
  assert.match(run(["pkg/free.go"]).stdout, /No open pull request/);
});

test("reads absolute paths, and does not answer for an empty change", (t) => {
  const run = setup(t, [pull(1, "a", ["src/other.ts"])]);
  const root = realpathSync(run.root);
  assert.match(run([join(root, "src/other.ts")]).stdout, /#1 /);
  assert.match(run(["."]).stdout, /#1 /);
  execFileSync("git", ["clean", "-qfd"], { cwd: root });
  execFileSync("git", ["checkout", "-qf", "main"], { cwd: root });
  assert.match(run().stdout, /^open-pr-overlap: could not check \(no changed files; pass the paths/);
});

test("leaves out this branch's own pull request, not a fork's same-named branch", (t) => {
  const run = setup(t, [
    pull(1, "mine", ["src/dirty.ts"]),
    pull(2, "mine", ["src/dirty.ts"], { isCrossRepository: true }),
  ]);
  const result = run();
  assert.doesNotMatch(result.stdout, /#1 /);
  assert.match(result.stdout, /#2 /);
});

test("reads every file of a pull request that gh cut short", (t) => {
  const cut = pull(7, "a", ["src/other.ts"], { changedFiles: 2 });
  const run = setup(t, `console.log(process.argv[2] === "api" ? "src/other.ts\\nsrc/dirty.ts" : ${JSON.stringify(JSON.stringify([cut]))})`);
  assert.match(run().stdout, /#7 [\s\S]*src\/dirty\.ts/);
});

test("warns for both paths of a renamed file, asking REST only where needed", (t) => {
  const renamed = pull(1, "a", ["src/new.go"], { files: [{ path: "src/new.go", changeType: "RENAMED" }] });
  const plain = pull(2, "b", ["src/x.go"], { files: [{ path: "src/x.go", changeType: "MODIFIED" }] });
  const run = setup(t, `const args = process.argv.slice(2);
    if (args[0] !== "api") console.log(${JSON.stringify(JSON.stringify([renamed, plain]))});
    else if (!args.some((arg) => arg.includes("pulls/1/files"))) process.exit(1);
    else console.log(args.at(-1).includes("previous_filename") ? "src/new.go\\nsrc/old.go" : "src/new.go");`);
  assert.match(run(["src/old.go"]).stdout, /#1 [\s\S]*src\/old\.go/);
  assert.match(run(["src/new.go"]).stdout, /#1 [\s\S]*src\/new\.go/);
});

test("reports a staged edit that the worktree undid", (t) => {
  const run = setup(t, [pull(1, "a", ["src/dirty.ts"])]);
  execFileSync("git", ["add", "src/dirty.ts"], { cwd: run.root });
  writeFileSync(join(run.root, "src/dirty.ts"), "1\n");
  assert.match(run().stdout, /#1 [\s\S]*src\/dirty\.ts/);
});

test("exits 0 with one line when it could not check, and never says there is no overlap", (t) => {
  const full = Array.from({ length: 200 }, (_, i) => pull(i + 1, "a", ["x.go"]));
  const broken = setup(t, "console.error('gh auth login required\\nsecond line'); process.exit(4)");
  const missing = setup(t, []);
  const slow = setup(t, "setTimeout(() => {}, 60000)");
  const results = [
    broken(),
    broken(["--base", "no-such-ref"]),
    setup(t, full)(),
    missing([], missing.root, { MULTICA_GH_PATH: "/no/such/gh" }),
    slow([], slow.root, { OPEN_PR_OVERLAP_TIMEOUT_MS: "500" }),
  ];
  for (const result of results) {
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stdout, /^open-pr-overlap: could not check[^\n]*\n$/);
    assert.equal(result.stderr, "");
  }
});
