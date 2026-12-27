#!/usr/bin/env node
// Warns when another open pull request already changes the code files you are
// about to change. It never blocks: it always exits 0, and prints one
// "could not check" line when gh is missing, signed out or slow.
//
// Usage: node scripts/check-open-pr-overlap.mjs [options] [paths...]
// Paths are files or folders, from the repository root. Without any it takes the
// files changed since the base, uncommitted and untracked ones too.
//   --repo <owner/name>  (default cheese-work/re-multica)
//   --base <ref>         (default origin/main)

import { execFileSync } from "node:child_process";
import { relative, resolve } from "node:path";
import { parseArgs } from "node:util";

import { NOISE } from "./check-upstream-overlap.mjs";

const LIMIT = 200;
// Per command.
const TIMEOUT_MS = Number(process.env.OPEN_PR_OVERLAP_TIMEOUT_MS) || 20_000;

const run = (command, args) =>
  execFileSync(command, args, { encoding: "utf8", maxBuffer: 1 << 28, stdio: ["ignore", "pipe", "pipe"], timeout: TIMEOUT_MS });
const git = (...args) => run("git", args).trim();
const lines = (text) => text.split(/[\0\n]/).filter(Boolean);

function changedFiles(root, base) {
  const from = git("merge-base", base, "HEAD");
  const list = (...args) => lines(run("git", ["-C", root, ...args, "-z"]));
  const diff = ["diff", "--name-only", "--no-renames"];
  // Base to index and index to worktree, apart: a staged edit that the worktree
  // undid is still committed.
  return [...new Set([
    ...list(...diff, "--cached", from),
    ...list(...diff),
    ...list("ls-files", "--others", "--exclude-standard"),
  ])];
}

function otherPulls(repo) {
  const gh = process.env.MULTICA_GH_PATH || "gh";
  const fields = "number,title,headRefName,headRefOid,isCrossRepository,changedFiles,files";
  const pulls = JSON.parse(run(gh, ["pr", "list", "-R", repo, "--state", "open", "--limit", String(LIMIT), "--json", fields]));
  if (pulls.length >= LIMIT) throw new Error(`${LIMIT} or more open pull requests; some were not read`);
  const branch = git("branch", "--show-current");
  const head = git("rev-parse", "HEAD");
  return pulls
    .filter((pull) => pull.headRefOid !== head && (pull.isCrossRepository || pull.headRefName !== branch))
    .map((pull) => ({
      ...pull,
      // gh returns at most 100 files per pull request, and only the new path of
      // a renamed one. REST has both, so ask it just for those.
      files: pull.files.length < pull.changedFiles || pull.files.some((file) => file.changeType === "RENAMED")
        ? lines(run(gh, ["api", "--paginate", `repos/${repo}/pulls/${pull.number}/files`,
          "--jq", ".[] | .filename, .previous_filename // empty"]))
        : pull.files.map((file) => file.path),
    }));
}

function main() {
  const { values, positionals } = parseArgs({
    allowPositionals: true,
    options: {
      repo: { type: "string", default: "cheese-work/re-multica" },
      base: { type: "string", default: "origin/main" },
    },
  });
  const root = git("rev-parse", "--show-toplevel");
  const wanted = positionals.length
    ? positionals.map((path) => relative(root, resolve(root, path)))
    : changedFiles(root, values.base);
  if (wanted.length === 0) throw new Error("no changed files; pass the paths you are about to edit");
  // "" is the repository root itself.
  const matches = (file) =>
    !NOISE.test(file) && wanted.some((path) => path === "" || file === path || file.startsWith(`${path}/`));
  const overlaps = otherPulls(values.repo)
    .map((pull) => ({ ...pull, shared: pull.files.filter(matches) }))
    .filter((pull) => pull.shared.length > 0);
  if (overlaps.length === 0) {
    console.log(`No open pull request changes the same code files (${wanted.length} paths checked).`);
    return;
  }
  console.log(`WARNING: ${overlaps.length} open pull request(s) already change these files. Read them before editing.`);
  for (const pull of overlaps) {
    console.log(`#${pull.number} ${pull.title} [${pull.headRefName}] https://github.com/${values.repo}/pull/${pull.number}`);
    for (const file of pull.shared) console.log(`  ${file}`);
  }
}

try {
  main();
} catch (error) {
  const reason = (error.stderr?.trim() || error.message).split("\n")[0];
  console.log(`open-pr-overlap: could not check (${reason}). Carry on; overlap is unknown.`);
}
