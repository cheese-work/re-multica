#!/usr/bin/env node
// Net production delta relative to upstream, so sync merges cost zero.
// Usage: node scripts/check-fork-size.mjs --base origin/main [--head HEAD]
// PR_BODY may carry a reviewer-assessed "Fork size exemption: <reason>" line.
import { execFileSync } from "node:child_process";

const FORK_TOTAL_CEILING = 32141;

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

// Legacy branches may predate the script or its budget. Other read errors fail closed.
function ceiling(commit) {
  if (!git("ls-tree", "--name-only", commit, "--", "scripts/check-fork-size.mjs")) return null;
  const source = git("show", `${commit}:scripts/check-fork-size.mjs`);
  const match = /^const FORK_TOTAL_CEILING = (\d+);$/m.exec(source);
  if (!match && source.includes("FORK_TOTAL_CEILING")) throw new Error("invalid fork total ceiling");
  return match ? Number(match[1]) : null;
}

// One immutable receipt per exemption avoids a shared counter edited by every PR.
function debtReceipts(commit) {
  const paths = git("ls-tree", "-r", "--name-only", commit, "--", "fork-features/size-exemptions");
  return new Map(paths.split("\n").filter(Boolean).map(path => {
    if (!/^fork-features\/size-exemptions\/[a-z0-9-]+\.json$/.test(path)) throw new Error("invalid debt receipt path");
    const source = git("show", `${commit}:${path}`);
    const receipt = JSON.parse(source);
    if (!Number.isSafeInteger(receipt.lines) || receipt.lines <= 0 ||
        typeof receipt.repayment !== "string" || !receipt.repayment.trim()) throw new Error(`invalid debt receipt: ${path}`);
    return [path, { ...receipt, source }];
  }));
}

try {
  const { head, base, upstream, main } = options();
  const total = fork(head, upstream);
  const ancestor = git("merge-base", head, base);
  const size = total - fork(ancestor, upstream);
  const mainTotal = fork(main, upstream);
  const change = total - mainTotal;
  const projected = mainTotal + size;
  console.log(`PR size: ${size} production lines (limit 300)`);
  console.log(`Fork total: ${total} production lines`);
  console.log(`Change against main: ${change} production lines`);
  const previous = ceiling(main) ?? FORK_TOTAL_CEILING; // first rollout
  const proposed = ceiling(head);
  const original = ceiling(ancestor);
  const changed = proposed !== null && proposed !== original;
  const limit = changed ? proposed : previous;
  console.log(`Projected fork total: ${projected} production lines`);
  console.log(`Fork total ceiling: ${limit} production lines`);
  if (changed && (limit > (original ?? previous) || limit > previous)) {
    throw new Error(`fork total ceiling cannot rise above ${Math.min(original ?? previous, previous)}`);
  }
  if (projected < limit) throw new Error(`lower the fork total ceiling to ${projected}`);
  const mergedDebt = Math.max(0, mainTotal - previous);
  const projectedDebt = Math.max(0, projected - limit);
  console.log(`Merged exemption debt: ${mergedDebt} production lines`);
  console.log(`Projected exemption debt: ${projectedDebt} production lines`);
  const mergedReceipts = debtReceipts(main);
  const originalReceipts = debtReceipts(ancestor);
  const receipts = debtReceipts(head);
  for (const [path, receipt] of originalReceipts) {
    if (receipts.get(path)?.source !== receipt.source) throw new Error(`debt receipt is immutable: ${path}`);
  }
  let addedDebt = 0;
  for (const [path, receipt] of receipts) {
    if (originalReceipts.has(path)) continue;
    if (mergedReceipts.has(path)) throw new Error(`debt receipt already exists on main: ${path}`);
    // Bootstrap only the debt already merged before receipt enforcement.
    if (path === "fork-features/size-exemptions/initial.json" && mergedReceipts.size === 0 && receipt.lines === mergedDebt) continue;
    addedDebt += receipt.lines;
  }
  const debtIncrease = Math.max(0, projectedDebt - mergedDebt);
  const reportReceipts = new Map([...mergedReceipts, ...receipts]);
  for (const [path, receipt] of reportReceipts) console.log(`Debt repayment (${path}, ${receipt.lines} lines granted): ${receipt.repayment}`);

  if (size > 300 || (size > 0 && projected > limit)) {
    if (/^[ \t]*Fork size exemption:[ \t]*\S[^\r\n]*$/im.test(process.env.PR_BODY ?? "")) {
      console.log("PR description carries an exemption; independent review must assess the reason.");
    } else {
      throw new Error("PR exceeds 300 production lines or the fork total ceiling. Split it, use a plugin, or add Fork size exemption: <what leaves in return, or owner ordered feature> to the PR body.");
    }
  }
  if (addedDebt !== debtIncrease) throw new Error(`debt receipt must record ${debtIncrease} new production lines (found ${addedDebt})`);
} catch (error) {
  console.error(`Fork size check failed: ${error.message}`);
  process.exitCode = 1;
}
