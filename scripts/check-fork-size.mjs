#!/usr/bin/env node
// Net production delta relative to upstream, so sync merges cost zero.
// Usage: node scripts/check-fork-size.mjs --base origin/main [--head HEAD]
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
  // test_connection.go or openapi-spec.ts still count.
  if (/(^|\/)(__tests__|__mocks__|tests?|testdata|test[-_]?helpers?|test[-_]?utils?|test[-_]?fixtures|fixtures|mocks)\//.test(path) ||
      /_test\.go$|\.(test|spec)\.[^/]+$/.test(path) ||
      /(^|\/)(test[-_]?helpers?|test[-_]?utils?|test[-_]?fixtures)\.[^/]+$/.test(path) ||
      /(^|\/)reserved-slugs\.ts$/.test(path)) return false;
  return /\.(go|sql)$/.test(path) || /^(apps|packages)\/.*\.(ts|tsx|js|jsx|mjs|css)$/.test(path);
}

function* productionDiff(base, head) {
  // NUL records preserve paths containing tabs/newlines; --no-renames makes moves
  // across the production boundary count as a deletion and an addition.
  const stats = git("diff", "--numstat", "--no-renames", "-z", base, head, "--");
  for (const row of stats.split("\0").filter(Boolean)) {
    const match = /^(\d+|-)\t(\d+|-)\t([\s\S]+)$/.exec(row);
    if (!match) throw new Error("unreadable numstat record");
    const [, added, deleted, path] = match;
    if (!production(path)) continue;
    if (added === "-" || deleted === "-") throw new Error(`cannot count binary production file: ${JSON.stringify(path)}`);
    yield [Number(added), Number(deleted)];
  }
}

function forkStats(commit, upstream) {
  const ancestor = git("merge-base", commit, upstream);
  let additions = 0;
  let deletions = 0;
  for (const [added, deleted] of productionDiff(ancestor, commit)) {
    additions += added;
    deletions += deleted;
  }
  return { additions, net: additions - deletions };
}

try {
  const { head, base, upstream, main } = options();
  const proposed = forkStats(head, upstream);
  const previous = forkStats(git("merge-base", head, base), upstream);
  const mainTotal = forkStats(main, upstream).net;
  const total = proposed.net;
  // Keep the PR metric based on fork additions when upstream deletions shrink the net total.
  const size = Math.max(total - previous.net, proposed.additions - previous.additions);
  console.log(`PR size: ${size} production lines`);
  console.log(`Fork total: ${total} production lines`);
  console.log(`Change against main: ${total - mainTotal} production lines`);
} catch (error) {
  console.log(`Fork size unavailable: ${error.message}`);
}
