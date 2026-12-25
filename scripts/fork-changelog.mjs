// Fork changelog line generator, ported from the previous fork (RC-232). Each merged
// PR publishes the sentence on its `Changelog:` line as a /changelog entry; PRs merged
// before the line rule come from the hand-written scripts/fork-changelog-backfill.json.
// Options (or env): startDate / FORK_CHANGELOG_START (YYYY-MM-DD, 00:00 ICT) and
// syncPrefix / FORK_CHANGELOG_SYNC_PREFIX.
import { readFileSync } from "node:fs";

const DEFAULT_START = "2026-12-21";
const DEFAULT_SYNC_PREFIX = "upstream-sync/";
const MAX_CODE_POINTS = 140;
const ICT_OFFSET_MS = 7 * 60 * 60 * 1000;
const LINE = /^Changelog(?:\((feat|fix|perf)\))?:\s?([^\n]*)$/;
const SECTIONS = { feat: "New Features", fix: "Bug Fixes", perf: "Improvements" };

// Everything invisible is stripped by Unicode property, not by list: default-ignorable
// (zero-width, bidi, fillers, variation selectors, tags), format, control, unassigned,
// private use, surrogates and line/paragraph separators. Valid emoji survive: a base
// keeps its skin tone, one VS16 and a joiner that leads into another pictograph; a
// keycap keeps its VS16; the three tag flags (England, Scotland, Wales) stay whole.
const INVISIBLE = "\\p{Default_Ignorable_Code_Point}\\p{Cf}\\p{Cc}\\p{Cn}\\p{Co}\\p{Cs}\\p{Zl}\\p{Zp}";
const tagFlag = (code) => `\u{1F3F4}${[...code].map((ch) => String.fromCodePoint(0xe0000 + ch.charCodeAt(0))).join("")}\u{E007F}`;
const TAG_FLAGS = ["gbeng", "gbsct", "gbwls"].map(tagFlag).join("|");
const STRIP_INVISIBLE = new RegExp(
  `(${TAG_FLAGS}|[0-9#*]\\ufe0f\\u20e3)|(\\p{Extended_Pictographic}[\\u{1F3FB}-\\u{1F3FF}]*)(\\ufe0f)?(\\u200d(?=\\p{Extended_Pictographic}))?|[${INVISIBLE}]`,
  "gu",
);
// Credential and issue-id probe only: NFKD folds look-alikes (full-width letters) and
// splits accented letters into base plus mark, then every mark is dropped so no mark can
// split a pattern or compose into a different letter first.
// Dash look-alikes fold to a hyphen (NFKD already folds U+2011 and U+FF0D).
const DASHES = /[\u2010-\u2015\u2212\ufe58\ufe63]/g;
const PROBE_MARKS = /[\p{Cf}\p{Mn}\p{Me}]/gu;
const TOKENS = [
  /gh[pousr]_[A-Za-z0-9]{10,}/,
  /github_pat_[A-Za-z0-9_]{10,}/,
  /\bsk-[A-Za-z0-9_-]{10,}/,
  /\bAKIA[0-9A-Z]{12,}/,
  /\beyJ[\w-]+\.[\w-]+\.[\w-]+/,
];

// Drops HTML comments (an unclosed one runs to the end) and fenced code. A fence
// closes only on the same character, at least as long, with nothing else on the line.
export function liveLines(body) {
  const text = body.replace(/\r\n?/g, "\n").replace(/<!--[\s\S]*?(-->|$)/g, "");
  let fence = null;
  return text.split("\n").filter((line) => {
    if (fence) {
      const close = /^ {0,3}(`{3,}|~{3,})\s*$/.exec(line);
      if (close && close[1][0] === fence[0] && close[1].length >= fence.length) fence = null;
      return false;
    }
    const open = /^ {0,3}(`{3,}|~{3,})/.exec(line);
    if (open) {
      fence = open[1];
      return false;
    }
    return true;
  });
}

const result = (status, text, override, warnings, overLimit = false) => ({ status, text, override, warnings, overLimit });

export function parseChangelogLine(body) {
  const matches = liveLines(typeof body === "string" ? body : "")
    .map((line) => LINE.exec(line))
    .filter(Boolean);
  if (matches.length === 0) return result("missing", null, null, []);
  const warnings = [];
  if (matches.length > 1) warnings.push("More than one Changelog line: the first one is used.");

  const [, override, raw] = matches[0];
  const spaced = raw.trim().replace(/[\t\v\f]/g, " ");
  const stripped = spaced.replace(STRIP_INVISIBLE, (match, whole, base, selector, joiner) => {
    if (whole) return whole;
    return base ? `${base}${selector ?? ""}${joiner ?? ""}` : "";
  });
  const cleaned = stripped.replace(/\s+/g, " ").trim();
  if (stripped !== spaced) warnings.push("Stripped invisible or control characters from the sentence.");
  if (cleaned === "") return result("missing", null, null, warnings);
  if (/<[^\s<>][^<>]*>/.test(cleaned)) {
    warnings.push("The Changelog line holds a <placeholder>.");
    return result("missing", null, null, warnings);
  }
  if (cleaned.toLowerCase() === "none") return result("none", null, null, warnings);
  const probe = cleaned.normalize("NFKD").replace(PROBE_MARKS, "").replace(DASHES, "-");
  if (TOKENS.some((token) => token.test(probe))) {
    warnings.push("The sentence looks like a credential and is hidden.");
    return result("parse-error", null, null, warnings);
  }
  if (/\b(?:CHE|RC)-\d+\b/i.test(probe)) {
    warnings.push("The sentence names an issue id and is hidden: users cannot open it.");
    return result("parse-error", null, null, warnings);
  }

  // Never cut: the PR check fails an over-limit line so its author shortens it, and
  // entries merged before that rule keep their complete sentence.
  const overLimit = [...cleaned].length > MAX_CODE_POINTS;
  if (overLimit) warnings.push(`The Changelog line is over ${MAX_CODE_POINTS} characters: shorten it to one short sentence.`);
  return result("text", cleaned, override ?? null, warnings, overLimit);
}

// A `[squash]` or `[merge]` marker may sit at either end of the title (RC-231).
const bareTitle = (title) => (title ?? "").replace(/^\[(?:squash|merge)\]\s+/i, "").replace(/\s+\[(?:squash|merge)\]$/i, "");
const titleType = (title) => /^([a-z]+)(?:\([^)]*\))?!?:/i.exec(bareTitle(title))?.[1].toLowerCase() ?? null;
const sectionOf = (key) => (key && Object.hasOwn(SECTIONS, key) ? SECTIONS[key] : undefined);

export function sectionFor(title, override) {
  return sectionOf(override) ?? sectionOf(titleType(title)) ?? "Improvements";
}

// --- revert detection -------------------------------------------------------

const REVERT_TITLE = /^Revert\s+"(.+)"(?:\s*\(#\d+\))?\s*$/i;
// Only a standalone directive line counts, never one quoted in prose, code or a comment.
const REVERT_LINE = /^\s*Reverts\s+cheese-work\/re-multica#(\d+)\s*$/i;
const bodyRevertTargets = (body) =>
  liveLines(typeof body === "string" ? body : "").flatMap((line) => REVERT_LINE.exec(line)?.[1] ?? []).map(Number);

const isRevertPr = (pr) => REVERT_TITLE.test(bareTitle(pr.title)) || bodyRevertTargets(pr.body).length > 0;

// PR numbers a revert PR points at: body line, then the quoted title.
function revertTargets(pr, prs) {
  const targets = new Set(bodyRevertTargets(pr.body));
  const inner = REVERT_TITLE.exec(bareTitle(pr.title))?.[1];
  if (inner) {
    const numbered = /\(#(\d+)\)\s*$/.exec(inner);
    const stripped = bareTitle(inner.replace(/\s*\(#\d+\)\s*$/, ""));
    const byTitle = prs.find((p) => p !== pr && (p.title === inner || bareTitle(p.title) === stripped));
    if (numbered) targets.add(Number(numbered[1]));
    else if (byTitle) targets.add(byTitle.number);
  }
  return targets;
}

// Edges point from a reverting commit to the commit it reverts. A revert that is
// itself reverted no longer hides its target.
function revertedShas(prs, commits) {
  const shas = new Set([...commits.map((c) => c.sha), ...prs.map((p) => p.mergeSha)]);
  const byNumber = new Map(prs.map((p) => [p.number, p]));
  const reverters = new Map(); // target sha -> Set of reverting shas
  const link = (from, to) => {
    if (!from || !to || from === to) return;
    if (!reverters.has(to)) reverters.set(to, new Set());
    reverters.get(to).add(from);
  };
  for (const pr of prs) {
    // A target outside the input (a backfilled PR) is keyed by its number.
    for (const n of revertTargets(pr, prs)) link(pr.mergeSha, byNumber.get(n)?.mergeSha ?? `#${n}`);
  }
  for (const commit of commits) {
    for (const [, prefix] of (commit.message ?? "").matchAll(/This reverts commit ([0-9a-f]{7,40})/gi)) {
      link(commit.sha, [...shas].find((s) => s.startsWith(prefix.toLowerCase())));
    }
  }
  const memo = new Map();
  const isReverted = (sha) => {
    if (memo.has(sha)) return memo.get(sha);
    memo.set(sha, false); // cycle guard
    const value = [...(reverters.get(sha) ?? [])].some((by) => !isReverted(by));
    memo.set(sha, value);
    return value;
  };
  const isReverter = (sha) => [...reverters.values()].some((from) => from.has(sha));
  return { isReverted, isReverter };
}

// --- deploys ----------------------------------------------------------------

// Hidden reasons that mean "a user-facing PR may have shipped without a note".
const COUNTED_HIDDEN = new Set(["none", "missing", "parse-error"]);

// One divider per successful deploy whose SHA is in the first-parent history (newest
// first). A redeploy or rollback of a SHA keeps its earliest success; the qualified build
// (commits[0]) is the Live deploy. A PR belongs to the oldest deploy that contains it: the
// deploy nearest to it at or after it in history, else Live.
function planDeploys(commits, deployments, versionOf = (sha) => sha.slice(0, 7)) {
  const index = new Map(commits.map((c, i) => [c.sha, i]));
  const earliest = new Map();
  for (const { sha, createdAt } of deployments) {
    const at = Date.parse(createdAt);
    if (!index.has(sha) || index.get(sha) === 0 || Number.isNaN(at)) continue;
    if (at < (earliest.get(sha) ?? Infinity)) earliest.set(sha, at);
  }
  // Live is the newest build: never dated before a previous deploy that finished later.
  const liveTime = Math.max(Date.parse(commits[0].time), ...earliest.values());
  const deploy = (sha, at) => ({ sha, version: versionOf(sha), deployedAt: new Date(at).toISOString(), hiddenCount: 0 });
  const deploys = [
    { ...deploy(commits[0].sha, liveTime), live: true },
    ...[...earliest].sort((a, b) => index.get(a[0]) - index.get(b[0])).map(([sha, at]) => deploy(sha, at)),
  ];
  const deployFor = (sha) => {
    const position = index.get(sha);
    if (position === undefined) return null;
    return deploys.slice(1).findLast((d) => index.get(d.sha) <= position) ?? deploys[0];
  };
  return { deploys, deployFor };
}

// --- evaluation -------------------------------------------------------------

export function optionsFromEnv(env) {
  const options = {};
  if (env.FORK_CHANGELOG_START) options.startDate = env.FORK_CHANGELOG_START;
  if (env.FORK_CHANGELOG_SYNC_PREFIX) options.syncPrefix = env.FORK_CHANGELOG_SYNC_PREFIX;
  return options;
}

const hidden = (reason, warnings = [], type = null) => ({ kind: "hidden", reason, warnings, type });

// One PR on its own: the generator's per-PR step.
export function evaluatePr(pr, options = {}) {
  const prefix = options.syncPrefix ?? DEFAULT_SYNC_PREFIX;
  const type = titleType(pr.title);
  if ((pr.headRef ?? "").startsWith(prefix)) return hidden("upstream-sync", [], type);
  if (isRevertPr(pr)) return hidden("reverted", [], type);
  const parsed = parseChangelogLine(pr.body);
  if (parsed.status !== "text") return hidden(parsed.status, parsed.warnings, type);
  return {
    kind: "entry",
    section: sectionFor(pr.title, parsed.override),
    text: parsed.text,
    warnings: parsed.warnings,
    overLimit: parsed.overLimit,
  };
}

// Hand-written entries for PRs merged before the live rule (default: next to this script).
export const loadBackfill = (path = new URL("./fork-changelog-backfill.json", import.meta.url)) =>
  JSON.parse(readFileSync(path, "utf8")).entries;

const startMs = (startDate) => {
  const ms = Date.parse(`${startDate}T00:00:00+07:00`);
  if (Number.isNaN(ms)) throw new Error(`Invalid start date: ${startDate}`);
  return ms;
};
const ictDate = (ms) => new Date(ms + ICT_OFFSET_MS).toISOString().slice(0, 10);

export function generateEntries({ prs, firstParent = null, deployments = null }, options = {}) {
  const start = startMs(options.startDate ?? DEFAULT_START);
  const commits = (firstParent ?? []).map((c) => (typeof c === "string" ? { sha: c, message: "" } : c));
  const onMain = firstParent ? new Set(commits.map((c) => c.sha)) : null;
  const considered = prs.filter((pr) => !onMain || onMain.has(pr.mergeSha));
  const { isReverted, isReverter } = revertedShas(considered, commits);

  // No deployment list (not read, or the read failed) leaves the page on its day grouping.
  const plan = deployments && commits.length ? planDeploys(commits, deployments, options.versionOf) : null;
  const entries = [];
  const hiddenList = [];
  const noteHidden = (pr, reason) => {
    hiddenList.push({ number: pr.number, reason });
    const deploy = COUNTED_HIDDEN.has(reason) ? plan?.deployFor(pr.mergeSha) : null;
    if (deploy) deploy.hiddenCount += 1;
  };
  const warnings = [];
  for (const pr of considered) {
    const mergedMs = Date.parse(pr.mergedAt);
    let hide = null;
    if ((pr.headRef ?? "").startsWith(options.syncPrefix ?? DEFAULT_SYNC_PREFIX)) hide = "upstream-sync";
    else if (Number.isNaN(mergedMs)) hide = "parse-error";
    else if (mergedMs < start) hide = "before-start-date";
    else if (isRevertPr(pr) || isReverter(pr.mergeSha) || isReverted(pr.mergeSha)) hide = "reverted";
    if (hide) {
      noteHidden(pr, hide);
      continue;
    }
    const evaluation = evaluatePr(pr, options);
    for (const message of evaluation.warnings) warnings.push({ number: pr.number, message });
    if (evaluation.kind === "hidden") {
      noteHidden(pr, evaluation.reason);
      continue;
    }
    const deploy = plan?.deployFor(pr.mergeSha);
    entries.push({
      id: `fork-pr-${pr.number}`,
      number: pr.number,
      mergedAt: new Date(mergedMs).toISOString(),
      date: ictDate(mergedMs),
      section: evaluation.section,
      text: evaluation.text,
      ...(deploy && { deploy: deploy.live ? "live" : deploy.sha }),
    });
  }
  // Backfill entries predate the live rule; a live PR entry of the same number wins.
  // A backfilled PR that is actively reverted is hidden like a live one.
  const live = new Set(entries.map((e) => e.number));
  const reverted = new Set(considered.filter((pr) => isReverted(pr.mergeSha)).map((pr) => pr.number));
  const backfillReverted = (n) => reverted.has(n) || isReverted(`#${n}`);
  entries.push(...(options.backfill ?? []).filter((e) => !live.has(e.number) && !backfillReverted(e.number)));
  entries.sort((a, b) => Date.parse(b.mergedAt) - Date.parse(a.mergedAt) || b.number - a.number);

  const byReason = {};
  for (const { reason } of hiddenList) byReason[reason] = (byReason[reason] ?? 0) + 1;
  return {
    entries,
    ...(plan && { deploys: plan.deploys }),
    hidden: hiddenList,
    warnings,
    counts: { shown: entries.length, hidden: hiddenList.length, byReason },
  };
}

export const serializeEntries = ({ entries, deploys }) => `${JSON.stringify({ entries, deploys }, null, 2)}\n`;
