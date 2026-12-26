#!/usr/bin/env node
// Net production delta relative to upstream, so sync merges cost zero.
// Usage: node scripts/check-fork-size.mjs --base origin/main [--head HEAD]
// PR_BODY may carry a reviewer-assessed "Fork size exemption: <reason>" line.
import { execFileSync } from "node:child_process";

function git(...args) {
  return execFileSync("git", args, { encoding: "utf8", maxBuffer: 64 * 1024 * 1024,
    stdio: ["ignore", "pipe", "pipe"] }).trim();
}

function options() {
  const refs = { base: process.env.GITHUB_BASE_REF ? `origin/${process.env.GITHUB_BASE_REF}` : "origin/main",
    head: "HEAD", upstream: "upstream/main", main: "origin/main" };
  for (let i = 2; i < process.argv.length; i += 2) {
    const key = process.argv[i].slice(2);
    if (!process.argv[i].startsWith("--") || !Object.hasOwn(refs, key) || !process.argv[i + 1]) {
      throw new Error(`expected --base, --head, --upstream or --main followed by a ref`);
    }
    refs[key] = process.argv[i + 1];
  }
  // Resolve once: refs cannot move between counts, and options cannot become Git flags.
  return Object.fromEntries(Object.entries(refs).map(([key, ref]) => {
    try { return [key, git("rev-parse", "--verify", "--end-of-options", `${ref}^{commit}`)]; }
    catch { throw new Error(`missing or invalid ${key} ref: ${ref}`); }
  }));
}

function production(path) {
  if (/^(docs|design|fork-features|scripts|\.github|\.agents|\.claude|e2e)\//.test(path) ||
      path.startsWith("apps/docs/") || path.startsWith("server/pkg/db/generated/")) return false;
  // Test directory names are exact path components. Production names such as
  // test_connection.go or openapi-spec.ts must still consume the budget.
  if (/(^|\/)(__tests__|__mocks__|tests?|testdata|test[-_]?helpers?|test[-_]?utils?|test[-_]?fixtures|fixtures|mocks)\//.test(path) ||
      /_test\.go$|\.(test|spec)\.[^/]+$/.test(path) ||
      /(^|\/)(test[-_]?helpers?|test[-_]?utils?|test[-_]?fixtures)\.[^/]+$/.test(path) ||
      /(^|\/)reserved-slugs\.ts$/.test(path)) return false;
  return /\.(go|sql)$/.test(path) || /^(apps|packages)\/.*\.(ts|tsx|js|jsx|mjs|css)$/.test(path);
}

function fork(commit, upstream) {
  const ancestor = git("merge-base", commit, upstream);
  // NUL records preserve paths containing tabs/newlines; --no-renames makes moves
  // across the production boundary count as a deletion and an addition.
  const stats = git("diff", "--numstat", "--no-renames", "-z", ancestor, commit, "--");
  let total = 0;
  for (const row of stats.split("\0").filter(Boolean)) {
    const match = /^(\d+|-)\t(\d+|-)\t([\s\S]+)$/.exec(row);
    if (!match) throw new Error("unreadable numstat record");
    const [, added, deleted, path] = match;
    if (!production(path)) continue;
    if (added === "-" || deleted === "-") throw new Error(`cannot count binary production file: ${JSON.stringify(path)}`);
    total += Number(added) - Number(deleted);
  }
  return total;
}

try {
  const { head, base, upstream, main } = options();
  const total = fork(head, upstream);
  const size = total - fork(git("merge-base", head, base), upstream);
  const change = total - fork(main, upstream);
  console.log(`PR size: ${size} production lines (limit 300)`);
  console.log(`Fork total: ${total} production lines`);
  console.log(`Change against main: ${change} production lines`);
  if (size > 300) {
    if (/^[ \t]*Fork size exemption:[ \t]*\S[^\r\n]*$/im.test(process.env.PR_BODY ?? "")) {
      console.log("PR description carries an exemption; independent review must assess the reason.");
    } else {
      throw new Error("PR exceeds 300 production lines. Split it, use a plugin, or add Fork size exemption: <reason> to the PR body.");
    }
  }
} catch (error) {
  console.error(`Fork size check failed: ${error.message}`);
  process.exitCode = 1;
}
