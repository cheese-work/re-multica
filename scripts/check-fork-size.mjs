#!/usr/bin/env node
// Net production delta relative to upstream, so sync merges cost zero.
// Usage: node scripts/check-fork-size.mjs --base origin/main [--head HEAD]
// PR_BODY may carry a classified exemption; PR_TITLE must be fix-type for fixes.
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";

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

function fork(commit, upstream) {
  const ancestor = git("merge-base", commit, upstream);
  let additions = 0;
  let deletions = 0;
  for (const [added, deleted] of productionDiff(ancestor, commit)) {
    additions += added;
    deletions += deleted;
  }
  return { additions, net: additions - deletions };
}

// Compare registration names so a fix can change an existing flag's default or help.
function addsCLIFlag(base, head) {
  const patch = git("diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--unified=0", base, head, "--",
    ":(glob)server/cmd/multica/**/*.go", ":(exclude)*_test.go");
  const added = new Set();
  const removed = new Set();
  const registration = /^([+-])\s*(?:[\w.]+\s*:?=\s*)?(\w+\.(?:Persistent)?Flags\(\))\.(?!Get|Lookup|Set|Changed|Mark|Visit|ShorthandLookup)[A-Z]\w*\(\s*(?:&[\w.]+,\s*)?["`]([\w-]+)["`]\s*,/;
  for (const line of patch.split("\n")) {
    const match = registration.exec(line);
    if (!match) continue;
    const [, sign, command, name] = match;
    (sign === "+" ? added : removed).add(`${command}:${name}`);
  }
  return [...added].some(flag => !removed.has(flag));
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

const WORKSPACE_SETUP_APPROVAL = "01a2bbf6-632f-773b-bb7f-fea0665c345e";
const WORKSPACE_SETUP_RECEIPTS = "fork-features/size-exemptions/rc-768-pr-";

function workspaceSetupGrant(main, head, addedReceipts, size, debtIncrease) {
  const grant = addedReceipts.find(([path, receipt]) =>
    path.startsWith(WORKSPACE_SETUP_RECEIPTS) || receipt.approval === WORKSPACE_SETUP_APPROVAL);
  if (!grant) return false;
  if (addedReceipts.length !== 1) throw new Error("RC-768 requires exactly one receipt per PR");
  const [path, receipt] = grant;
  if (receipt.approval !== WORKSPACE_SETUP_APPROVAL) throw new Error("RC-768 receipt requires the exact approval");

  const eventPath = process.env.GITHUB_EVENT_PATH;
  const pr = eventPath ? JSON.parse(readFileSync(eventPath, "utf8")).pull_request : null;
  if (!Number.isSafeInteger(pr?.number) || pr.number <= 0 || path !== `${WORKSPACE_SETUP_RECEIPTS}${pr.number}.json`) {
    throw new Error("RC-768 receipt must match the GitHub PR number");
  }
  const issue = / \(RC-([1-9]\d*)\) \[(?:squash|merge)\]$/.exec(process.env.PR_TITLE ?? "")?.[1];
  const linkedParent = /^Part of RC-768[ \t]*\r?$/m.test(process.env.PR_BODY ?? "");
  // F has a known child issue. Future child scope is checked in independent review.
  if (pr.base?.ref !== "main" || !linkedParent || !issue || issue === "768" ||
      receipt.issue !== `RC-${issue}` || typeof receipt.slice !== "string" ||
      !/^(?:[F-M]|G[12])$/.test(receipt.slice) ||
      (receipt.slice === "F") !== (issue === "1019")) {
    throw new Error("RC-768 receipt is outside the approved F–M scope");
  }
  if (size <= 0 || size > 300) throw new Error("RC-768 grant is subject to the 300-line PR limit");
  if (receipt.netLines !== size) throw new Error(`RC-768 receipt must record ${size} net production lines`);
  if (receipt.lines !== debtIncrease) throw new Error(`RC-768 receipt must record ${debtIncrease} lines of new debt`);

  // Read introduction commits on main, including squash and merge commits.
  // A revert removes outstanding debt but cannot refund this grant.
  const history = git("log", "--first-parent", "--diff-merges=first-parent", "--no-renames",
    "--diff-filter=A", "--format=%H", "--name-only", main, "--", `${WORKSPACE_SETUP_RECEIPTS}*.json`);
  let spent = 0;
  let commit;
  for (const row of history.split("\n").filter(Boolean)) {
    if (!row.startsWith(WORKSPACE_SETUP_RECEIPTS)) {
      commit = row;
      continue;
    }
    if (row === path) throw new Error(`RC-768 receipt was already spent: ${path}`);
    const { netLines } = JSON.parse(git("show", `${commit}:${row}`));
    if (!Number.isSafeInteger(netLines) || netLines < 1 || netLines > 300) {
      throw new Error(`invalid RC-768 grant history: ${row}`);
    }
    spent += netLines;
  }
  if (spent + size > 3000) throw new Error(`RC-768 grant exceeds the 3000-line cumulative limit (${spent} already spent)`);
  // Parallel grants must edit the same line to different PR numbers, so a
  // stale passing check cannot let both merge without a conflict and recheck.
  const budget = git("show", `${head}:fork-features/fork-size-budget.md`);
  const marker = budget.match(/^- \*\*Last RC-768 grant PR:\*\* (.+)$/gm);
  if (marker?.length !== 1 || marker[0] !== `- **Last RC-768 grant PR:** #${pr.number}`) {
    throw new Error("RC-768 update the shared last-grant PR marker to this PR number");
  }
  console.log(`RC-768 workspace setup grant: ${spent + size}/3000 net production lines after this PR; independent review required.`);
  return true;
}

function cumulativeGrant({ main, ancestor, head, addedReceipts, size, debtIncrease, changed }, { issue, approval, limit }) {
  const receipts = `fork-features/size-exemptions/${issue.toLowerCase()}-pr-`;
  const title = process.env.PR_TITLE ?? "";
  const inScope = (issue !== "RC-1153" || /^feat\(connections\): /.test(title)) && new RegExp(` \\(${issue}\\)(?: \\[(?:squash|merge)\\])?$`).test(title);
  const grant = addedReceipts.find(([path, receipt]) =>
    path.startsWith(receipts) || receipt.approval === approval);
  if (inScope) {
    let changedLines = 0;
    for (const [added, deleted] of productionDiff(ancestor, head)) changedLines += added + deleted;
    if (changedLines > 300) throw new Error(`${issue} allows at most 300 changed production lines per PR`);
    if (size > 0 && debtIncrease > 0 && !grant) throw new Error(`${issue} growth above the ceiling requires its approved receipt`);
  }
  if (!grant) return false;

  const [path, receipt] = grant;
  const eventPath = process.env.GITHUB_EVENT_PATH;
  const pr = eventPath ? JSON.parse(readFileSync(eventPath, "utf8")).pull_request : null;
  const repo = "cheese-work/re-multica";
  if (!inScope || pr?.base?.ref !== "main" || pr.base.repo?.full_name !== repo || pr.head?.repo?.full_name !== repo) {
    throw new Error(`${issue} receipt is outside the approved scope`);
  }
  if (!Number.isSafeInteger(pr.number) || pr.number <= 0 || path !== `${receipts}${pr.number}.json`) {
    throw new Error(`${issue} receipt must match the GitHub PR number`);
  }
  if (receipt.approval !== approval || addedReceipts.length !== 1 ||
      size <= 0 || size > 300 || changed || receipt.netLines !== size || receipt.lines !== debtIncrease) {
    throw new Error(`${issue} requires one exact approval receipt for measured net growth and new debt at the existing ceiling`);
  }

  const budget = "fork-features/fork-size-budget.md";
  const marker = new RegExp(`^- \\*\\*Last ${issue} grant PR:\\*\\* (.+)$`, "gm");
  const currentMarkers = [...git("show", `${main}:${budget}`).matchAll(marker)];
  if (currentMarkers.length !== 1 || !/^(?:none|#[1-9]\d*)$/.test(currentMarkers[0][1])) {
    throw new Error(`${issue} grant is closed or its policy is missing from main`);
  }
  const nextMarker = git("show", `${head}:${budget}`).match(marker);
  if (nextMarker?.length !== 1 || nextMarker[0] !== `- **Last ${issue} grant PR:** #${pr.number}`) {
    throw new Error(`${issue} update the shared last-grant PR marker to this PR number`);
  }

  // Count receipt introductions on main, even when a later commit repaid the debt.
  const history = git("log", "--first-parent", "--diff-merges=first-parent", "--no-renames",
    "--diff-filter=A", "--format=%H", "--name-only", main, "--", `${receipts}*.json`);
  let spent = 0;
  let commit;
  for (const row of history.split("\n").filter(Boolean)) {
    if (!row.startsWith(receipts)) {
      commit = row;
      continue;
    }
    if (row === path) throw new Error(`${issue} receipt was already spent: ${path}`);
    const { netLines } = JSON.parse(git("show", `${commit}:${row}`));
    if (!Number.isSafeInteger(netLines) || netLines < 1 || netLines > 300) {
      throw new Error(`invalid ${issue} grant history: ${row}`);
    }
    spent += netLines;
  }
  const total = spent + size;
  if (total > limit) {
    throw new Error(`${issue} grant exceeds the ${limit}-line cumulative limit (${spent} already spent)`);
  }
  const description = `${issue} grant used: ${total}/${limit} net production lines`;
  if (!(process.env.PR_BODY ?? "").split(/\r?\n/).includes(description)) {
    throw new Error(`${issue} PR description must include "${description}"`);
  }
  console.log(`${description}. Independent review required.`);
  return true;
}

const ACCESS_ROADMAP_APPROVAL = "01a2c52f-83c5-7f32-8c19-8d2dd75c64d9";
const ACCESS_ROADMAP_RECEIPTS = "fork-features/size-exemptions/rc-773-pr-";
const ACCESS_ROADMAP_LIMIT = 1500;

function accessRoadmapMarkers(commit) {
  const path = "fork-features/fork-size-budget.md";
  if (!git("ls-tree", "--name-only", commit, "--", path)) return [];
  const marker = /^- \*\*Last RC-773 grant PR:\*\* (.*)$/gm;
  return [...git("show", `${commit}:${path}`).matchAll(marker)].map(([, value]) => value);
}

function accessRoadmapGrant({ main, ancestor, head, addedReceipts, size, debtIncrease, changed }) {
  const grant = addedReceipts.find(([path, receipt]) =>
    path.startsWith(ACCESS_ROADMAP_RECEIPTS) || receipt.approval === ACCESS_ROADMAP_APPROVAL);
  const nextMarkers = accessRoadmapMarkers(head);
  if (!grant) {
    const originalMarkers = accessRoadmapMarkers(ancestor);
    const same = JSON.stringify(nextMarkers) === JSON.stringify(originalMarkers);
    const initializes = nextMarkers.length === 1 && nextMarkers[0] === "none" &&
      originalMarkers.length === 0 && accessRoadmapMarkers(main).length === 0;
    if (!same && !initializes) {
      throw new Error("RC-773 cannot change the last-grant PR marker without a grant");
    }
    return false;
  }
  const [path, receipt] = grant;
  if (receipt.approval !== ACCESS_ROADMAP_APPROVAL) throw new Error("RC-773 receipt requires the exact approval");

  const eventPath = process.env.GITHUB_EVENT_PATH;
  const pr = eventPath ? JSON.parse(readFileSync(eventPath, "utf8")).pull_request : null;
  if (!Number.isSafeInteger(pr?.number) || pr.number <= 0 || path !== `${ACCESS_ROADMAP_RECEIPTS}${pr.number}.json`) {
    throw new Error("RC-773 receipt must match the GitHub PR number");
  }
  const repo = "cheese-work/re-multica";
  const issue = / \(RC-([1-9]\d*)\) \[(?:squash|merge)\]$/.exec(process.env.PR_TITLE ?? "")?.[1];
  const linkedRoadmap = /^Part of RC-773[ \t]*\r?$/m.test(process.env.PR_BODY ?? "");
  // Independent review verifies that the linked issue and full diff belong to the access roadmap.
  if (pr.base?.ref !== "main" || pr.base.repo?.full_name !== repo || pr.head?.repo?.full_name !== repo ||
      !linkedRoadmap || !issue || receipt.issue !== `RC-${issue}`) {
    throw new Error("RC-773 receipt is outside the approved access roadmap scope");
  }
  if (size <= 0 || size > 300) throw new Error("RC-773 grant is subject to the 300-line PR limit");
  if (addedReceipts.length !== 1 || changed || receipt.netLines !== size || receipt.lines !== debtIncrease) {
    throw new Error("RC-773 requires one receipt for measured net growth and new debt at the existing ceiling");
  }

  // Keep the maximum for each receipt across rebase commits and later repayments.
  const history = git("log", "--first-parent", "--diff-merges=first-parent", "--no-renames", "--diff-filter=AM",
    "--format=%H", "--name-only", main, "--", `${ACCESS_ROADMAP_RECEIPTS}*.json`);
  const charged = new Map();
  let commit;
  for (const row of history.split("\n").filter(Boolean)) {
    if (!row.startsWith(ACCESS_ROADMAP_RECEIPTS)) {
      commit = row;
      continue;
    }
    if (row === path) throw new Error(`RC-773 receipt was already spent: ${path}`);
    const { approval, netLines } = JSON.parse(git("show", `${commit}:${row}`));
    if (approval !== ACCESS_ROADMAP_APPROVAL || !Number.isSafeInteger(netLines) || netLines < 1 || netLines > 300) {
      throw new Error(`invalid RC-773 grant history: ${row}`);
    }
    charged.set(row, Math.max(charged.get(row) ?? 0, netLines));
  }
  const spent = [...charged.values()].reduce((sum, lines) => sum + lines, 0);
  const total = spent + size;
  if (total > ACCESS_ROADMAP_LIMIT) {
    throw new Error(`RC-773 grant exceeds the ${ACCESS_ROADMAP_LIMIT}-line cumulative limit (${spent} already spent)`);
  }

  // Concurrent grants must change the same line and reconcile against main before merging.
  const currentMarkers = accessRoadmapMarkers(main);
  if (currentMarkers.length !== 1 || !/^(?:none|#[1-9]\d*)$/.test(currentMarkers[0])) {
    throw new Error("RC-773 grant is closed or its policy marker is missing from main");
  }
  if (nextMarkers.length !== 1 || nextMarkers[0] !== `#${pr.number}`) {
    throw new Error("RC-773 update the shared last-grant PR marker to this PR number");
  }
  console.log(`RC-773 access roadmap grant: ${total}/${ACCESS_ROADMAP_LIMIT} net production lines after this PR; independent review required.`);
  return true;
}

try {
  const { head, base, upstream, main } = options();
  const proposedFork = fork(head, upstream);
  const ancestor = git("merge-base", head, base);
  const baseFork = fork(ancestor, upstream);
  const mainTotal = fork(main, upstream).net;
  const total = proposedFork.net;
  const net = total - baseFork.net;
  // A PR can repay growth by removing additions made by the fork. New
  // upstream deletions reduce the checkout's footprint but earn no PR credit.
  const size = Math.max(net, proposedFork.additions - baseFork.additions);
  const change = total - mainTotal;
  const projected = mainTotal + net;
  const budgetProjection = mainTotal + size;
  console.log(`PR size: ${size} production lines (limit 300)`);
  if (size > net) console.log(`Excluded ${size - net} upstream deletions from PR credit`);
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
  let removedDebt = 0;
  for (const [path, receipt] of originalReceipts) {
    if (!receipts.has(path)) { removedDebt += receipt.lines; continue; }
    if (receipts.get(path).source !== receipt.source) throw new Error(`debt receipt is immutable: ${path}`);
  }
  // A revert may remove its grant, but only alongside at least that much repayment.
  if (removedDebt > Math.max(0, -size)) throw new Error("deleted debt receipts exceed production repayment");
  let addedDebt = 0;
  const addedReceipts = [];
  for (const [path, receipt] of receipts) {
    if (originalReceipts.has(path)) continue;
    if (mergedReceipts.has(path)) throw new Error(`debt receipt already exists on main: ${path}`);
    addedReceipts.push([path, receipt]);
    // Bootstrap only the debt already merged before receipt enforcement.
    if (path === "fork-features/size-exemptions/initial.json" && mergedReceipts.size === 0 && receipt.lines === mergedDebt) continue;
    addedDebt += receipt.lines;
  }
  const debtIncrease = Math.max(0, projectedDebt - mergedDebt);
  const reportReceipts = new Map([...mergedReceipts, ...receipts]);
  for (const [path, receipt] of reportReceipts) console.log(`Debt repayment (${path}, ${receipt.lines} lines granted): ${receipt.repayment}`);

  // Owner-approved once for RC-762; never authorize an already merged grant.
  const oncePath = "fork-features/size-exemptions/rc-762-package-run-token.json";
  const once = receipts.get(oncePath);
  const rc762Once = once && !originalReceipts.has(oncePath) && !mergedReceipts.has(oncePath)
    && once.approval === "01a2b7d5-336a-74b1-aded-c572c7b22951"
    && once.lines <= 207 && size > 0 && size <= 207 && addedDebt === once.lines
    && git("log", "-1", "--format=%H", main, "--", oncePath) === "";
  // Owner-approved once for the server scope; a reverted grant stays spent.
  const docGrantPath = "fork-features/size-exemptions/rc-890-project-docs-server.json";
  const docGrant = receipts.get(docGrantPath);
  const rc890Once = docGrant && !originalReceipts.has(docGrantPath) && !mergedReceipts.has(docGrantPath)
    && docGrant.approval === "01a2b83f-c23d-7f3c-a991-f8a16c43e0b0"
    && docGrant.lines <= 750 && size > 0 && size <= 750 && addedDebt === docGrant.lines
    && git("log", "-1", "--format=%H", main, "--", docGrantPath) === "";
  // Owner-approved once for PR #316 capability foundation; a reverted grant stays spent.
  const capabilityGrantPath = "fork-features/size-exemptions/rc-774-capability-foundation.json";
  const capabilityGrant = receipts.get(capabilityGrantPath);
  const rc774Once = capabilityGrant && !originalReceipts.has(capabilityGrantPath) && !mergedReceipts.has(capabilityGrantPath)
    && capabilityGrant.approval === "01a2b875-0fbb-78d7-95e5-5738b7c7eef2"
    && capabilityGrant.lines <= 230 && size > 0 && size <= 230 && addedDebt === capabilityGrant.lines
    && git("log", "-1", "--format=%H", main, "--", capabilityGrantPath) === "";


  // Owner-approved once for PR #354's routing observation.
  const routingGrantPath = "fork-features/size-exemptions/rc-356-difficulty-routing.json";
  const routingGrant = receipts.get(routingGrantPath);
  const rc356Receipt = routingGrant && !originalReceipts.has(routingGrantPath) && !mergedReceipts.has(routingGrantPath)
    && routingGrant.approval === "01a2bc32-0126-73b6-b182-4fe786a000a5"
    && routingGrant.lines === debtIncrease && addedDebt === routingGrant.lines && size > 0 && size <= 300
    && git("log", "-1", "--full-history", "--format=%H", main, "--", routingGrantPath) === "";
  const routingPR = rc356Receipt && process.env.GITHUB_EVENT_PATH
    ? JSON.parse(readFileSync(process.env.GITHUB_EVENT_PATH, "utf8")).pull_request
    : null;
  const rc356Once = routingPR?.number === 354 && routingPR.base?.ref === "main";

  // A different PR cannot spend a reserved receipt through an ordinary exemption.
  const singlePRGrants = [
    {
      issue: "RC-1151", path: "fork-features/size-exemptions/rc-1151-comment-run-lock.json",
      approval: "01a2c508-73f3-7011-8843-8410a9d0b350", max: 300, scope: "comments",
      branch: "agent/devpool/rc-1151-comment-run-lock", feature: "finished-run comment lock",
    },
    {
      issue: "RC-973", path: "fork-features/size-exemptions/rc-973-discord-port.json",
      approval: "01a2baed-2321-716e-85d2-5e0904c734ad", number: 398, max: 3700, scope: "discord",
      feature: "Discord port",
    },
    {
      issue: "RC-1053", path: "fork-features/size-exemptions/rc-1053-workspace-stop.json",
      approval: "01a2c4c2-768e-7038-a152-5a03b155224c", number: 585, max: 250, scope: "access",
      feature: "workspace Stop server enforcement",
    },
    {
      issue: "RC-1141", path: "fork-features/size-exemptions/rc-1141-vault-projects.json",
      approval: "01a2bffd-a84f-735a-b7aa-f79979f7b305", number: 478, max: 100, scope: "access",
      feature: "vault-projects",
    },
    {
      issue: "RC-166", path: "fork-features/size-exemptions/rc-166-issue-metadata.json",
      approval: "01a2c0eb-ae2a-7cf3-8179-47f5dd268cd8", number: 491, max: 150, scope: "issues",
      feature: "issue metadata",
    },
    {
      issue: "RC-1228", path: "fork-features/size-exemptions/rc-1228-review-admission.json",
      approval: "01a2c4c0-12af-7cc9-8736-88ee52892fd1", max: 450, scope: "review",
      branch: "agent/devpool/rc-1228-review-admission", feature: "server review admission",
    },
    {
      issue: "RC-1297", path: "fork-features/size-exemptions/rc-1297-comment-verification.json",
      approval: "01a2c52e-618b-7cf4-9194-2c00429aa99a", max: 500, scope: "comments",
      branch: "agent/devpool/rc-1297-comment-verification", feature: "server shell-block verification",
      maxChanged: 500,
    },
  ];
  let singlePRGrant;
  for (const grant of singlePRGrants) {
    const added = addedReceipts.find(([path, receipt]) =>
      path === grant.path || receipt.approval === grant.approval);
    if (!added) continue;
    const { issue, path, approval, max, scope, feature, branch } = grant;
    const [receiptPath, receipt] = added;
    const number = grant.number ?? receipt.pr;
    const title = new RegExp(`^feat\\(${scope}\\): .+ \\(${issue}\\)(?: \\[(?:squash|merge)\\])?$`);
    const eventPath = process.env.GITHUB_EVENT_PATH;
    const pr = eventPath ? JSON.parse(readFileSync(eventPath, "utf8")).pull_request : null;
    const repo = "cheese-work/re-multica";
    if (receiptPath !== path || !title.test(process.env.PR_TITLE ?? "") ||
        !Number.isSafeInteger(number) || number <= 0 || pr?.number !== number || pr.base?.ref !== "main" ||
        pr.base.repo?.full_name !== repo || pr.head?.repo?.full_name !== repo ||
        (branch && pr.head.ref !== branch)) {
      const target = branch ? `from ${branch} with its PR number in the receipt` : `PR #${number}`;
      throw new Error(`${issue} grant is restricted to ${feature} ${target} into cheese-work/re-multica main`);
    }
    if (receipt.approval !== approval || addedReceipts.length !== 1 ||
        receipt.lines !== debtIncrease || size <= 0 || size > max || changed) {
      throw new Error(`${issue} requires one approved receipt for the measured debt and 1–${max} net production lines at the existing ceiling`);
    }
    if (grant.maxChanged) {
      const lines = Array.from(productionDiff(ancestor, head))
        .reduce((total, [added, deleted]) => total + added + deleted, 0);
      if (lines > grant.maxChanged) throw new Error(`${issue} allows a maximum of ${grant.maxChanged} changed production lines`);
    }
    if (git("log", "-1", "--full-history", "--format=%H", main, "--", path)) {
      throw new Error(`${issue} grant is already spent`);
    }
    singlePRGrant = { issue, number, max };
  }

  // Main must receive this policy before PR #414 can spend its grant.
  const questionGrantPath = "fork-features/size-exemptions/rc-1037-question-card-quality.json";
  const questionGrant = receipts.get(questionGrantPath);
  const rc1037Title = /^feat\(questions\): .+ \(RC-1037\)(?: \[(?:squash|merge)\])?$/.test(process.env.PR_TITLE ?? "");
  const rc1037Once = rc1037Title && questionGrant && !originalReceipts.has(questionGrantPath) && !mergedReceipts.has(questionGrantPath)
    && questionGrant.approval === "01a2bc0c-997d-769e-ba6d-99beeb26d47d"
    && questionGrant.lines === debtIncrease && addedDebt === questionGrant.lines && size > 0 && size <= 200
    && git("log", "-1", "--full-history", "--format=%H", main, "--", questionGrantPath) === "";

  // Bind this grant to the Slice 1 branch and its PR before checking the normal exemptions.
  const slice1Path = "fork-features/size-exemptions/rc-422-model-connections-slice-1.json";
  const slice1Approval = "01a2bc52-e66c-76f2-a2e0-b9b5be84e93e";
  const slice1Title = "feat(connections): add model connections for Claude runs (RC-422) [squash]";
  const slice1Grant = addedReceipts.find(([path, receipt]) => path === slice1Path || receipt.approval === slice1Approval);
  if (process.env.PR_TITLE === slice1Title && size > 0 && !slice1Grant) {
    throw new Error("RC-422 Slice 1 requires its approved debt receipt");
  }
  if (slice1Grant) {
    const [path, receipt] = slice1Grant;
    const eventPath = process.env.GITHUB_EVENT_PATH;
    const pr = eventPath ? JSON.parse(readFileSync(eventPath, "utf8")).pull_request : null;
    if (process.env.PR_TITLE !== slice1Title || pr?.base?.ref !== "main" ||
        pr.head?.ref !== "agent/devpool/rc-422-model-connections-slice-1" ||
        pr.head.repo?.full_name !== "cheese-work/re-multica" ||
        !Number.isSafeInteger(pr.number) || pr.number <= 0 || receipt.pr !== pr.number) {
      throw new Error("RC-422 grant requires the matching Slice 1 PR into main");
    }
    if (path !== slice1Path || receipt.approval !== slice1Approval || addedReceipts.length !== 1 ||
        receipt.lines !== debtIncrease || size <= 0 || size > 3000 || changed) {
      throw new Error("RC-422 requires one approved receipt for the measured debt and 1–3,000 net production lines at the existing ceiling");
    }
    if (git("log", "-1", "--full-history", "--format=%H", main, "--", slice1Path)) {
      throw new Error("RC-422 grant is already spent");
    }
  }

  // Main must receive this policy before the Pull requests feature can spend it.
  const pullRequestsGrantPath = "fork-features/size-exemptions/rc-1058-pull-requests.json";
  const pullRequestsGrant = addedReceipts.find(([path]) => path === pullRequestsGrantPath)?.[1];
  if (pullRequestsGrant) {
    const title = /^feat\(pull-requests\): .+ \(RC-1058\)(?: \[(?:squash|merge)\])?$/;
    const eventPath = process.env.GITHUB_EVENT_PATH;
    const pr = eventPath ? JSON.parse(readFileSync(eventPath, "utf8")).pull_request : null;
    // Different PR numbers in the same receipt path force concurrent grants to conflict.
    if (!title.test(process.env.PR_TITLE ?? "") || pr?.base?.ref !== "main" ||
        !Number.isSafeInteger(pr.number) || pr.number <= 0 || pullRequestsGrant.pr !== pr.number) {
      throw new Error("RC-1058 receipt requires a matching Pull requests PR into main");
    }
    if (pullRequestsGrant.approval !== "01a2bc3c-2ce0-74f2-a9de-23d8ed99280d" ||
        addedReceipts.length !== 1 || pullRequestsGrant.lines !== debtIncrease || size <= 0 || size > 1000) {
      throw new Error("RC-1058 requires one approved receipt for the measured debt and 1–1,000 net production lines");
    }
    if (git("log", "-1", "--full-history", "--format=%H", main, "--", pullRequestsGrantPath)) {
      throw new Error("RC-1058 grant is already spent");
    }
  }

  // Only the approved workspace dashboard PR can claim this receipt.
  const dashboardGrantPath = "fork-features/size-exemptions/rc-661-workspace-dashboard.json";
  const dashboardGrant = addedReceipts.find(([path]) => path === dashboardGrantPath)?.[1];
  if (dashboardGrant) {
    const title = /^feat\(dashboards\): .+ \(RC-661\)(?: \[(?:squash|merge)\])?$/;
    const eventPath = process.env.GITHUB_EVENT_PATH;
    const pr = eventPath ? JSON.parse(readFileSync(eventPath, "utf8")).pull_request : null;
    if (!title.test(process.env.PR_TITLE ?? "") || pr?.number !== 235 || pr.base?.ref !== "main") {
      throw new Error("RC-661 grant is restricted to dashboard PR #235 into main");
    }
    if (dashboardGrant.approval !== "01a2bc4a-df99-77ba-9fdc-3093b6d807bf" ||
        addedReceipts.length !== 1 || dashboardGrant.lines !== debtIncrease || size <= 0 || size > 300 || changed) {
      throw new Error("RC-661 requires one approved receipt for the measured debt and 1–300 net production lines at the existing ceiling");
    }
    if (git("log", "-1", "--full-history", "--format=%H", main, "--", dashboardGrantPath)) {
      throw new Error("RC-661 grant is already spent");
    }
    console.log("RC-661 one-time owner-approved workspace dashboard receipt (300-line maximum); independent review required.");
  }

  const sandboxVisibilityPath = "fork-features/size-exemptions/rc-719-sandbox-visibility.json";
  const sandboxHistoryPath = "fork-features/size-exemptions/rc-719-run-history.json";
  const sandboxApproval = "01a2bd62-8615-7472-bfb4-41f0714d0cba";
  const sandboxGrant = addedReceipts.find(([path, receipt]) =>
    path === sandboxVisibilityPath || path === sandboxHistoryPath || receipt.approval === sandboxApproval);
  if (sandboxGrant) {
    const [path, receipt] = sandboxGrant;
    const repo = "cheese-work/re-multica";
    const eventPath = process.env.GITHUB_EVENT_PATH;
    const pr = eventPath ? JSON.parse(readFileSync(eventPath, "utf8")).pull_request : null;
    if (pr?.base?.ref !== "main" || pr.base.repo?.full_name !== repo || pr.head?.repo?.full_name !== repo ||
        !Number.isSafeInteger(pr.number) || pr.number <= 0 || receipt.pr !== pr.number) {
      throw new Error("RC-719 grant requires the matching same-repository PR into main");
    }
    const title = process.env.PR_TITLE;
    const visibility = path === sandboxVisibilityPath && pr.number === 441 &&
      title === "feat(runtimes): show sandbox state (RC-719) [squash]";
    // The history PR is opened after the launcher is ready, so reserve its branch in advance.
    const history = path === sandboxHistoryPath && pr.number !== 441 &&
      pr.head.ref === "agent/devpool/rc-719-run-history" &&
      title === "feat(runtimes): show sandbox launch history (RC-719) [squash]";
    if (!visibility && !history) throw new Error("RC-719 grant is restricted to #441 and the run-history PR");
    if (receipt.approval !== sandboxApproval || addedReceipts.length !== 1 ||
        receipt.lines !== debtIncrease || size <= 0 || size > 300 || changed) {
      throw new Error("RC-719 requires one approved receipt for the measured debt and 1–300 net production lines at the existing ceiling");
    }
    if (git("log", "-1", "--full-history", "--format=%H", main, "--", path)) {
      throw new Error("RC-719 grant for this PR is already spent");
    }
  }

  // Owner-approved once for PR #393's simbox checkout guard. Any other PR adding
  // this receipt fails here: an ordinary exemption would otherwise spend the grant.
  const simboxGrantPath = "fork-features/size-exemptions/rc-971-simbox-guard.json";
  const simboxGrant = addedReceipts.find(([path]) => path === simboxGrantPath)?.[1];
  if (simboxGrant) {
    const title = /^feat\(guards\): .+ \(RC-971\)(?: \[(?:squash|merge)\])?$/;
    const eventPath = process.env.GITHUB_EVENT_PATH;
    const pr = eventPath ? JSON.parse(readFileSync(eventPath, "utf8")).pull_request : null;
    if (!title.test(process.env.PR_TITLE ?? "") || pr?.number !== 393 || pr.base?.ref !== "main") {
      throw new Error("RC-971 grant is restricted to simbox guard PR #393 into main");
    }
    if (simboxGrant.approval !== "01a2bd7b-c01a-731c-a46b-bc14c0aa12cb" ||
        addedReceipts.length !== 1 || simboxGrant.lines !== debtIncrease || size <= 0 || size > 21 || changed) {
      throw new Error("RC-971 requires one approved receipt for the measured debt and 1–21 net production lines at the existing ceiling");
    }
    if (git("log", "-1", "--full-history", "--format=%H", main, "--", simboxGrantPath)) {
      throw new Error("RC-971 grant is already spent");
    }
  }

  const rc768Grant = workspaceSetupGrant(main, head, addedReceipts, size, debtIncrease);
  const grantContext = { main, ancestor, head, addedReceipts, size, debtIncrease, changed };
  const rc1114Grant = cumulativeGrant(grantContext, {
    issue: "RC-1114", approval: "01a2bfdf-03f8-7ca6-9a78-198a428ef585", limit: 1200,
  });
  const rc1153Grant = cumulativeGrant(grantContext, {
    issue: "RC-1153", approval: "01a2c4b9-9702-7752-baf8-1524c16e1947", limit: 480,
  });
  const rc773Grant = accessRoadmapGrant({ main, ancestor, head, addedReceipts, size, debtIncrease, changed });
  const exemption = /^[ \t]*Fork size exemption:[ \t]*(fix|security) -[ \t]*(\S[^\r\n]*)$/m.exec(process.env.PR_BODY ?? "");
  if (exemption?.[1] === "fix" && addsCLIFlag(ancestor, head)) {
    throw new Error("a fix exemption cannot add a CLI flag; remove the exemption and offset the production lines");
  }
  if (slice1Grant) {
    console.log("RC-422 one-time owner-approved model connections Slice 1 receipt (3,000-line maximum); independent review required.");
  } else if (sandboxGrant) {
    console.log("RC-719 one-time owner-approved receipt for this PR (300-line maximum); independent review required.");
  } else if (singlePRGrant) {
    const { issue, number, max } = singlePRGrant;
    console.log(`${issue} one-time owner-approved PR #${number} receipt (${max}-line maximum); independent review required.`);
  } else if (simboxGrant) {
    console.log("RC-971 one-time owner-approved PR #393 receipt (21-line maximum); independent review required.");
  } else if (size > 300 || (size > 0 && budgetProjection > limit && !rc768Grant && !rc1114Grant && !rc773Grant && !rc1153Grant)) {
    const fixTitle = /^fix(?:\([^()\r\n]+\))?!?:[ \t]+\S/.test(process.env.PR_TITLE ?? "");
    if (!rc762Once && !rc890Once && !rc774Once && !rc1037Once && !rc356Once && !pullRequestsGrant && !dashboardGrant && (!exemption || (exemption[1] === "fix" && !fixTitle))) {
      const reason = size > net ? "New upstream deletions cannot offset fork growth. " : "";
      throw new Error(reason + 'PR exceeds 300 production lines or the fork total ceiling: remove as many net production lines as the PR adds, in the same PR. Only "Fork size exemption: fix - <what was broken>" (with a fix-type PR title) or "Fork size exemption: security - <what was exposed>" may be reviewed for exemption.');
    }
    if (pullRequestsGrant) console.log("RC-1058 one-time owner-approved Pull requests receipt (1,000-line maximum); independent review required.");
    else if (rc356Once) console.log("RC-356 one-time owner-approved PR #354 receipt (300-line maximum); independent review required.");
    else if (rc1037Once) {
      const eventPath = process.env.GITHUB_EVENT_PATH;
      if (eventPath && JSON.parse(readFileSync(eventPath, "utf8")).pull_request?.number !== 414) {
        throw new Error("RC-1037 grant is restricted to GitHub PR #414");
      }
      console.log("RC-1037 one-time owner-approved question card receipt (200-line maximum); independent review required.");
    } else if (rc774Once) console.log("RC-774 one-time owner-approved PR #316 receipt (230-line maximum); independent review required.");
    else if (rc890Once) console.log("RC-890 one-time owner-approved server receipt (750-line maximum); independent review required.");
    else if (rc762Once) console.log("RC-762 one-time owner-approved receipt (207-line maximum); independent review required.");
    else if (!dashboardGrant) console.log(`PR description carries a ${exemption[1]} exemption; independent review must assess the diff.`);
  }
  if (addedDebt !== debtIncrease) {
    const receipt = debtIncrease > 0
      ? ` Set the new fork-features/size-exemptions/<change>.json receipt to {"lines": ${debtIncrease}, "repayment": "<repayment plan>"}.`
      : " Remove the unneeded new debt receipt.";
    throw new Error(`debt receipt must record ${debtIncrease} new production lines (found ${addedDebt}).${receipt}`);
  }
} catch (error) {
  console.error(`Fork size check failed: ${error.message}`);
  process.exitCode = 1;
}
