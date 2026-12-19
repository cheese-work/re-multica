#!/usr/bin/env node
// Deterministic rule-doc budget, duplicate-rule, weekly-freeze, and RC-51 G4 work-mix guard.
// Runs offline in CI on JSON bundles/fixtures or live via read-only `multica` CLI readbacks.
import { execFileSync } from "node:child_process";
import { readFileSync, realpathSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { encode } from "gpt-tokenizer/encoding/o200k_base";

const DAY_MS = 86_400_000;
const NO_SPECIAL = { allowedSpecial: new Set(), disallowedSpecial: new Set() };
const ACTIVE_STATUSES = new Set(["running", "in_progress", "claimed"]);
const IDLE_STATUSES = new Set(["cancelled", "queued", "pending"]);
const STOPWORDS = new Set(["a", "an", "and", "are", "as", "at", "be", "by", "each", "for", "from", "in", "is", "it", "its", "of", "on", "or", "per", "that", "the", "this", "to", "with"]);
const POINTER_RE = /^(?:see|use|follow|refer to|check|details in|defined in|governed by|xem thêm|for [^,.]{1,50},\s*see)\b/i;
const BOILERPLATE_RE = /^(?:no action needed|no further (?:action|setup) needed|not applicable|n\/a|tbd|none)\.?$/i;
const STRICT_LIMIT_RE = /\b(?:must|never|cannot|forbid|cap|at most|at least)\b|<=|>=|%/i;
const NORMATIVE_RE = /\b(?:must|never|cannot|forbid|require|requires|limit|limits|budget|keep|cap|allow|max|min|hold|protect|avoid|prove|do not|don't|no)\b|<=|>=|%/i;
const ISSUE_OR_REV_RE = /\b(?:[A-Z]{2,10}-\d+|[rv]\d+)\b/g;

export const countO200kTokens = (text) => encode(text, NO_SPECIAL).length;
export const unicodeLength = (line) => [...line].length;
const parseIsoMs = (v) => (typeof v === "string" && v.trim() && Number.isFinite(Date.parse(v)) ? Date.parse(v) : null);
const isNum = (v, min, max = Infinity) => typeof v === "number" && Number.isFinite(v) && v >= min && v <= max;

export function checkDocBudgets(docs, { maxTokens = 1200, maxLineChars = 180 } = {}) {
  if (!isNum(maxTokens, 1) || !isNum(maxLineChars, 1)) return { metrics: [], violations: [{ code: "invalid_config", message: "Invalid maxTokens or maxLineChars" }] };
  if (!Array.isArray(docs) || docs.length === 0) return { metrics: [], violations: [{ code: "no_docs", message: "No rule documents provided" }] };
  const [metrics, violations] = [[], []];
  for (const entry of docs) {
    const content = entry.doc?.content;
    if (typeof content !== "string") { violations.push({ code: "invalid_doc_content", doc: entry.label, message: `${entry.label}: missing string content` }); continue; }
    const tokens = countO200kTokens(content);
    const lines = content.split(/\r?\n/);
    let [maxLine, maxLineNum] = [0, 0];
    for (let i = 0; i < lines.length; i++) {
      const len = unicodeLength(lines[i]);
      if (len > maxLine) [maxLine, maxLineNum] = [len, i + 1];
      if (len > maxLineChars) violations.push({ code: "line_width_excess", doc: entry.label, line: i + 1, actual: len, limit: maxLineChars, message: `${entry.label} L${i + 1}: ${len} Unicode chars exceeds ${maxLineChars}` });
    }
    if (tokens > maxTokens) violations.push({ code: "token_budget_excess", doc: entry.label, actual: tokens, limit: maxTokens, message: `${entry.label}: ${tokens} o200k_base tokens exceeds ${maxTokens}` });
    metrics.push({ label: entry.label, id: entry.doc.id ?? null, revision: entry.doc.revision ?? null, versionCount: entry.doc.version_count ?? null, tokens, maxTokens, lines: lines.length, maxLineChars: maxLine, maxLineNum, lineLimit: maxLineChars });
  }
  return { metrics, violations };
}

function extractClauses(label, content) {
  const clauses = [];
  let inFence = false;
  for (const [idx, rawLine] of content.split(/\r?\n/).entries()) {
    const trimmed = rawLine.trim();
    if (/^```/.test(trimmed)) { inFence = !inFence; continue; }
    if (inFence || !trimmed || /^#{1,6}\s/.test(trimmed) || /^[-*_]{3,}$/.test(trimmed) || /^\|?[\s:-]+\|[\s|:-]*$/.test(trimmed)) continue;
    const unlinked = trimmed.replace(/^[-*+]\s+/, "").replace(/^\d+\.\s+/, "").replace(/\[([^\]]+)\]\([^)]+\)/g, "$1");
    for (const part of unlinked.split(/(?<=[.!?])\s+(?=[A-ZÀ-Ỹ[`-])|;\s+/)) {
      const raw = part.trim();
      if (!raw) continue;
      const norm = raw.normalize("NFKC").replace(/[*_`~]/g, "").replace(/≤/g, "<=").replace(/≥/g, ">=").replace(/(\d),(\d{3})\b/g, "$1$2");
      const withoutRefs = norm.replace(ISSUE_OR_REV_RE, " ");
      if (BOILERPLATE_RE.test(norm) || (POINTER_RE.test(norm) && !/\b\d+(?:\.\d+)?%?\b/.test(withoutRefs) && !STRICT_LIMIT_RE.test(norm))) continue;
      const tokens = (norm.toLowerCase().match(/[\p{L}\p{N}]+/gu) ?? []).filter((t) => !STOPWORDS.has(t));
      const hasNormative = NORMATIVE_RE.test(norm);
      if (tokens.length < 5 && !(tokens.length >= 2 && hasNormative)) continue;
      clauses.push({ doc: label, line: idx + 1, raw, key: tokens.join(" "), tokens, set: new Set(tokens), nums: new Set(withoutRefs.match(/\b\d+\b/g) ?? []), shingles: new Set(tokens.slice(0, -2).map((_, i) => `${tokens[i]} ${tokens[i + 1]} ${tokens[i + 2]}`)), hasNormative });
    }
  }
  return clauses;
}

const jaccard = (a, b) => {
  if (!a.size || !b.size) return 0;
  let inter = 0;
  for (const x of a) if (b.has(x)) inter++;
  return inter / (a.size + b.size - inter);
};

export function checkDuplicateRules(docs) {
  const all = (docs ?? []).flatMap((d) => (typeof d.doc?.content === "string" ? extractClauses(d.label, d.doc.content) : []));
  const violations = [];
  for (let i = 0; i < all.length; i++) {
    for (let j = i + 1; j < all.length; j++) {
      const [a, b] = [all[i], all[j]];
      let kind = a.key === b.key ? "exact" : null;
      if (!kind && a.tokens.length >= 6 && b.tokens.length >= 6) {
        const shared = [...a.set].filter((t) => b.set.has(t)).length;
        const wordSim = jaccard(a.set, b.set);
        if ((wordSim >= 0.65 && shared >= 5) || jaccard(a.shingles, b.shingles) >= 0.5) kind = "near_duplicate";
        else if (a.doc !== b.doc && a.hasNormative && b.hasNormative && [...a.nums].some((n) => b.nums.has(n))) {
          const nonNumShared = [...a.set].filter((t) => !/^\d+$/.test(t) && b.set.has(t)).length;
          if (nonNumShared >= 3 && wordSim >= 0.35) kind = "restated_rule";
        }
      }
      if (kind) violations.push({ code: "duplicate_standing_rule", kind, first: { doc: a.doc, line: a.line, text: a.raw }, second: { doc: b.doc, line: b.line, text: b.raw }, message: `Duplicate standing rule (${kind}): ${a.doc}:L${a.line} <-> ${b.doc}:L${b.line}` });
    }
  }
  return { violations };
}

export function checkWeeklyFreeze(docs, opts = {}) {
  const { asOf, freezeStart = null, windowDays = 7, maxBatches = 1, batchWindowSeconds = 900, maxDocAgeSeconds = 86400, bundleFetchedAt = null } = opts;
  if (!isNum(windowDays, Number.MIN_VALUE) || !isNum(maxBatches, 0) || !isNum(batchWindowSeconds, 0) || !isNum(maxDocAgeSeconds, 0)) {
    return { batches: [], windowStart: null, windowEnd: asOf ?? null, violations: [{ code: "invalid_config", message: "Invalid freeze window configuration" }] };
  }
  const violations = [];
  const asOfMs = parseIsoMs(asOf);
  if (asOfMs === null) return { batches: [], windowStart: null, windowEnd: asOf ?? null, violations: [{ code: "invalid_timestamp", message: "Invalid or missing asOf timestamp" }] };
  const freezeMs = freezeStart ? parseIsoMs(freezeStart) : null;
  if (freezeStart && freezeMs === null) violations.push({ code: "invalid_timestamp", message: `Invalid freezeStart: ${freezeStart}` });
  const rollingStartMs = asOfMs - windowDays * DAY_MS;
  const revisions = [];

  for (const entry of docs ?? []) {
    const fetchedRaw = entry.fetched_at ?? bundleFetchedAt;
    const fetchedMs = fetchedRaw ? parseIsoMs(fetchedRaw) : null;
    if (fetchedRaw && fetchedMs === null) violations.push({ code: "invalid_timestamp", doc: entry.label, message: `${entry.label}: invalid fetched_at` });
    else if (fetchedMs !== null && asOfMs - fetchedMs > maxDocAgeSeconds * 1000) {
      const ageSeconds = Math.round((asOfMs - fetchedMs) / 1000);
      violations.push({ code: "stale_doc_readback", doc: entry.label, ageSeconds, limitSeconds: maxDocAgeSeconds, message: `${entry.label}: readback age ${ageSeconds}s exceeds ${maxDocAgeSeconds}s` });
    }
    const history = Array.isArray(entry.history) ? entry.history : [];
    if (history.length === 0) { violations.push({ code: "missing_history", doc: entry.label, message: `${entry.label}: revision history is empty` }); continue; }
    let [maxNum, latestMs] = [-1, -1];
    for (const h of history) {
      const createdMs = parseIsoMs(h.created_at);
      if (createdMs === null) { violations.push({ code: "invalid_timestamp", doc: entry.label, message: `${entry.label}: history entry missing created_at` }); continue; }
      if (typeof h.number === "number" && h.number > maxNum) maxNum = h.number;
      if (createdMs > latestMs) latestMs = createdMs;
      if (createdMs > asOfMs) violations.push({ code: "future_revision", doc: entry.label, version: h.number, message: `${entry.label} v${h.number}: revision is newer than asOf` });
      else if (createdMs > rollingStartMs && (freezeMs === null || createdMs >= freezeMs)) {
        revisions.push({ doc: entry.label, number: h.number ?? null, issue_id: h.issue_id ?? null, created_at: h.created_at, ms: createdMs });
      }
    }
    const [docUpdatedMs, verCount] = [parseIsoMs(entry.doc?.updated_at), entry.doc?.version_count];
    if ((typeof verCount === "number" && maxNum < verCount) || (docUpdatedMs !== null && latestMs < docUpdatedMs - 1000)) violations.push({ code: "stale_history", doc: entry.label, message: `${entry.label}: history (v${maxNum}) lags behind doc (v${verCount})` });
    else if ((typeof verCount === "number" && maxNum > verCount) || (docUpdatedMs !== null && latestMs > docUpdatedMs + 1000)) violations.push({ code: "stale_doc", doc: entry.label, message: `${entry.label}: doc (v${verCount}) lags behind history (v${maxNum})` });
  }

  revisions.sort((a, b) => a.ms - b.ms || a.doc.localeCompare(b.doc));
  const batches = [];
  for (const rev of revisions) {
    const prev = batches.at(-1);
    const sameIssue = !prev || !prev.issueId || !rev.issue_id || prev.issueId === rev.issue_id;
    const item = { doc: rev.doc, number: rev.number, created_at: rev.created_at, issue_id: rev.issue_id };
    if (prev && rev.ms - prev.startMs <= batchWindowSeconds * 1000 && sameIssue) {
      prev.end = rev.created_at;
      if (!prev.issueId && rev.issue_id) prev.issueId = rev.issue_id;
      prev.revisions.push(item);
    } else batches.push({ start: rev.created_at, end: rev.created_at, startMs: rev.ms, issueId: rev.issue_id, revisions: [item] });
  }
  if (batches.length > maxBatches) violations.push({ code: "second_batch_in_window", actual: batches.length, limit: maxBatches, message: `${batches.length} edit batches across rule docs in rolling ${windowDays}d window (max ${maxBatches})` });
  return { batches: batches.map(({ startMs: _ignore, ...rest }) => rest), windowStart: new Date(freezeMs !== null ? Math.max(freezeMs, rollingStartMs) : rollingStartMs).toISOString(), windowEnd: new Date(asOfMs).toISOString(), violations };
}

const mayOverlap = (sMs, eMs, cMs, startMs, endMs) => {
  if (cMs !== null && cMs >= endMs && (sMs === null || sMs >= endMs)) return false;
  if (sMs !== null && eMs !== null && eMs < sMs) return Math.max(sMs, eMs) > startMs && Math.min(sMs, eMs) < endMs;
  if (sMs === null && eMs !== null) return eMs > startMs;
  if (sMs !== null && eMs === null) return sMs < endMs;
  return true;
};

export function evaluateG4WorkMix(snapshot, opts = {}) {
  const { asOf = null, windowStart = null, windowEnd = null, windowDays = 7, minProductRatio = 0.8, maxSnapshotAgeSeconds = 86400, productProjectIds = [], nonProductProjectIds = [], productIssueIds = [], productIdentifiers = [] } = opts;
  const blank = (reason) => ({ verdict: "HOLD", reasons: [reason], productSeconds: 0, metaSeconds: 0, unknownSeconds: 0, totalSeconds: 0, productRatio: null, unmeasuredRuns: 0 });
  if (!isNum(windowDays, Number.MIN_VALUE) || !isNum(maxSnapshotAgeSeconds, 0) || !isNum(minProductRatio, Number.MIN_VALUE, 1)) return blank("g4_invalid_config");
  if (!snapshot || typeof snapshot !== "object" || snapshot.schema !== "rc146-snapshot/1" || !Array.isArray(snapshot.runs) || !Array.isArray(snapshot.issues)) return blank("g4_invalid_snapshot");
  const capturedMs = parseIsoMs(snapshot.captured_at);
  const asOfMs = asOf ? parseIsoMs(asOf) : capturedMs;
  const endMs = windowEnd ? parseIsoMs(windowEnd) : capturedMs;
  const startMs = windowStart ? parseIsoMs(windowStart) : (endMs !== null ? endMs - windowDays * DAY_MS : null);
  if (capturedMs === null || asOfMs === null || endMs === null || startMs === null || endMs <= startMs) return blank("g4_invalid_window");
  const reasons = [];
  if (capturedMs > asOfMs) reasons.push("g4_future_snapshot");
  if (asOfMs - capturedMs > maxSnapshotAgeSeconds * 1000 || capturedMs < endMs) reasons.push("g4_stale_snapshot");
  if (!productProjectIds.length && !productIssueIds.length && !productIdentifiers.length) reasons.push("g4_unconfigured_projects");

  const issues = new Map((snapshot.issues ?? []).map((i) => [i.id, i]));
  const [prodP, nonProdP, prodI, prodId] = [new Set(productProjectIds), new Set(nonProductProjectIds), new Set(productIssueIds), new Set(productIdentifiers)];
  const seen = new Set();
  let [productSeconds, metaSeconds, unknownSeconds, unmeasuredRuns, countedRuns] = [0, 0, 0, 0, 0];

  for (const r of snapshot.runs) {
    const hasId = typeof r?.id === "string" && r.id.trim().length > 0;
    if (hasId && seen.has(r.id)) continue;
    if (hasId) seen.add(r.id);
    const [sMs, cMs] = [parseIsoMs(r?.started_at), parseIsoMs(r?.created_at)];
    let eMs = parseIsoMs(r?.completed_at);
    if (sMs !== null && eMs === null && ACTIVE_STATUSES.has(r?.status)) eMs = Math.min(endMs, capturedMs);
    if (!hasId) {
      const overlap = sMs !== null && eMs !== null && eMs >= sMs ? Math.min(eMs, endMs) - Math.max(sMs, startMs) : null;
      if ((overlap !== null && overlap > 0) || (overlap === null && mayOverlap(sMs, eMs, cMs, startMs, endMs))) {
        unmeasuredRuns++;
        if (overlap > 0) unknownSeconds += overlap / 1000;
      }
      continue;
    }
    if (sMs === null && IDLE_STATUSES.has(r.status)) continue;
    if (sMs === null || eMs === null || eMs < sMs) { if (mayOverlap(sMs, eMs, cMs, startMs, endMs)) unmeasuredRuns++; continue; }
    const [cs, ce] = [Math.max(sMs, startMs), Math.min(eMs, endMs)];
    if (ce <= cs) continue;
    const sec = (ce - cs) / 1000;
    countedRuns++;
    const iss = r.issue_id ? issues.get(r.issue_id) : null;
    if (!r.issue_id || !iss || !iss.project_id) {
      if (iss && (prodI.has(iss.id) || prodId.has(iss.identifier))) productSeconds += sec;
      else unknownSeconds += sec;
    } else if (prodI.has(iss.id) || prodId.has(iss.identifier) || prodP.has(iss.project_id)) productSeconds += sec;
    else if (nonProdP.size === 0 || nonProdP.has(iss.project_id)) metaSeconds += sec;
    else unknownSeconds += sec;
  }

  const totalSeconds = productSeconds + metaSeconds + unknownSeconds;
  const productRatio = totalSeconds > 0 ? productSeconds / totalSeconds : null;
  if (totalSeconds === 0) reasons.push("g4_empty_window");
  if (unmeasuredRuns > 0) reasons.push("g4_unmeasured_runs");
  if (productRatio !== null && productRatio < minProductRatio) reasons.push("g4_below_threshold");
  return { verdict: reasons.length === 0 ? "PASS" : "HOLD", reasons, capturedAt: snapshot.captured_at, windowStart: new Date(startMs).toISOString(), windowEnd: new Date(endMs).toISOString(), countedRuns, unmeasuredRuns, productSeconds: Number(productSeconds.toFixed(3)), metaSeconds: Number(metaSeconds.toFixed(3)), unknownSeconds: Number(unknownSeconds.toFixed(3)), totalSeconds: Number(totalSeconds.toFixed(3)), productRatio: productRatio === null ? null : Number(productRatio.toFixed(6)), minProductRatio };
}

export function evaluateGuard(bundle, options = {}) {
  const docs = bundle?.docs ?? [];
  const asOf = options.asOf ?? bundle?.fetched_at ?? new Date().toISOString();
  const budgets = checkDocBudgets(docs, options);
  const duplicates = checkDuplicateRules(docs);
  const freeze = checkWeeklyFreeze(docs, { ...options, asOf, bundleFetchedAt: bundle?.fetched_at ?? null });
  const violations = [...budgets.violations, ...duplicates.violations, ...freeze.violations];
  const docsOk = violations.length === 0;
  const hasOptSnap = Object.hasOwn(options, "snapshot") && options.snapshot !== undefined;
  const hasBundleSnap = Boolean(bundle && typeof bundle === "object" && Object.hasOwn(bundle, "g4_snapshot") && bundle.g4_snapshot !== undefined);
  const g4 = hasOptSnap || hasBundleSnap ? evaluateG4WorkMix(hasOptSnap ? options.snapshot : bundle.g4_snapshot, { ...options, asOf }) : null;
  const exitCode = !docsOk ? 1 : (g4 && g4.verdict !== "PASS" ? 2 : 0);
  return { ok: exitCode === 0, docsOk, exitCode, asOf, docs: budgets.metrics, freeze, g4, violations };
}

function fetchLiveBundle(docSpecs, multicaBin) {
  const fetchedAt = new Date().toISOString();
  const docs = docSpecs.map((spec) => {
    const eq = spec.indexOf("=");
    if (eq <= 0) throw new Error(`Invalid --doc spec "${spec}", expected <label>=<doc-id>`);
    const [label, id] = [spec.slice(0, eq), spec.slice(eq + 1)];
    const doc = JSON.parse(execFileSync(multicaBin, ["doc", "get", id, "--output", "json"], { encoding: "utf8" }));
    const history = JSON.parse(execFileSync(multicaBin, ["doc", "history", id, "--output", "json"], { encoding: "utf8" }));
    return { label, fetched_at: fetchedAt, doc, history };
  });
  return { fetched_at: fetchedAt, docs };
}

const VALUE_FLAGS = { "--bundle": "bundlePath", "--write-bundle": "writeBundlePath", "--snapshot": "snapshotPath", "--config": "configPath", "--multica-bin": "multicaBin", "--as-of": "asOf", "--freeze-start": "freezeStart", "--g4-window-start": "windowStart", "--g4-window-end": "windowEnd" };
const NUM_FLAGS = { "--max-tokens": ["maxTokens", 1, Infinity], "--max-line-chars": ["maxLineChars", 1, Infinity], "--window-days": ["windowDays", Number.MIN_VALUE, Infinity], "--batch-window-seconds": ["batchWindowSeconds", 0, Infinity], "--max-doc-age-seconds": ["maxDocAgeSeconds", 0, Infinity], "--max-snapshot-age-seconds": ["maxSnapshotAgeSeconds", 0, Infinity], "--g4-min-ratio": ["minProductRatio", Number.MIN_VALUE, 1] };
const LIST_FLAGS = { "--doc": "docSpecs", "--product-project": "productProjectIds", "--non-product-project": "nonProductProjectIds", "--product-issue": "productIdentifiers" };

function parseCli(argv) {
  const opts = { docSpecs: [], productProjectIds: [], nonProductProjectIds: [], productIdentifiers: [] };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--live") opts.live = true;
    else if (a === "--json") opts.json = true;
    else if (a in VALUE_FLAGS || a in NUM_FLAGS || a in LIST_FLAGS) {
      if (i + 1 >= argv.length) throw new Error(`Missing value for ${a}`);
      const val = argv[++i];
      if (a in VALUE_FLAGS) opts[VALUE_FLAGS[a]] = val;
      else if (a in NUM_FLAGS) {
        const [key, min, max] = NUM_FLAGS[a];
        const n = val.trim() === "" ? Number.NaN : Number(val);
        if (!isNum(n, min, max)) throw new Error(`Invalid numeric value for ${a}: "${val}"`);
        opts[key] = n;
      } else opts[LIST_FLAGS[a]].push(val);
    } else throw new Error(`Unknown flag: ${a}`);
  }
  return opts;
}

function main() {
  const cli = parseCli(process.argv.slice(2));
  const cfg = cli.configPath ? JSON.parse(readFileSync(cli.configPath, "utf8")) : {};
  if (!cfg || typeof cfg !== "object" || Array.isArray(cfg)) throw new Error("Config JSON must be an object");
  const bundle = cli.live ? fetchLiveBundle(cli.docSpecs, cli.multicaBin ?? process.env.MULTICA_CLI_PATH ?? "multica") : (cli.bundlePath ? JSON.parse(readFileSync(cli.bundlePath, "utf8")) : null);
  if (!bundle || typeof bundle !== "object" || Array.isArray(bundle)) throw new Error("Provide a valid --bundle <path> object or --live --doc <label>=<id>");
  if (cli.writeBundlePath) writeFileSync(cli.writeBundlePath, `${JSON.stringify(bundle, null, 2)}\n`);
  const merged = { ...cfg, ...cli };
  for (const key of ["productProjectIds", "nonProductProjectIds", "productIdentifiers"]) merged[key] = [...(cfg[key] ?? []), ...(cli[key] ?? [])];
  if (cli.snapshotPath) merged.snapshot = JSON.parse(readFileSync(cli.snapshotPath, "utf8"));
  const result = evaluateGuard(bundle, merged);
  if (cli.json) console.log(JSON.stringify(result, null, 2));
  else {
    const docsStr = result.docs.map((d) => `${d.label}=${d.tokens}/${d.maxTokens}tok,maxL=${d.maxLineChars}/${d.lineLimit}`).join(" ");
    const g4Str = result.g4 ? ` g4=${result.g4.verdict}(${result.g4.productRatio === null ? "n/a" : `${(result.g4.productRatio * 100).toFixed(2)}%`},unknown=${result.g4.unknownSeconds}s)` : "";
    console.log(`${result.docsOk ? "DOCS:PASS" : "DOCS:FAIL"} ${docsStr} batches=${result.freeze.batches.length}${g4Str}`);
    for (const v of result.violations) console.error(`  FAIL [${v.code}] ${v.message}`);
  }
  process.exit(result.exitCode);
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) main();
