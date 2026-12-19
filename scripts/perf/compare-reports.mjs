#!/usr/bin/env node
// Compares two regression-guard report directories built from the same
// fixtures. Statement counts are exact, so any increase fails. Mounted rows are
// exact too, and a drop fails as well as growth: a board that lost its cards
// is not faster. So does an incomplete or invalid report: a missing file, read,
// size or count, a skipped guard, a run without samples, a blank board column,
// repeated cards, or a thread that lost reply anchors or the scrolled reply.
// Each report carries its fixture and a digest of the seeded data; reports
// without them, or from different fixtures, are not comparable. Timing and
// allocation ratios are advisory: they are flagged above the thresholds but
// never fail, because shared machines move absolute clocks.
// Usage: node scripts/perf/compare-reports.mjs <baseline-dir> <candidate-dir>
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

export const ADVISORY = { p95: 1.5, allocs: 1.2, wall: 1.5 };
export const BACKEND_READS = ["board_list", "pull_request_summaries", "issue_detail", "issue_threads", "issue_timeline"];
export const UI_VIEWS = ["board", "thread"];
export const SIZES = [10, 1000];

const ratio = (a, b) => (a > 0 ? b / a : 1);
const fmt = (r) => `${r.toFixed(2)}x`;
const median = (xs) => [...xs].sort((x, y) => x - y)[Math.floor(xs.length / 2)];
const count = (n) => Number.isInteger(n) && n >= 0;

/** Why a UI run's counts cannot be trusted; empty when they are valid. */
function invalidView(view, run) {
  if (!count(run.mounted)) return ["mounted is not a count"];
  if (view === "board") {
    const problems = [];
    if (run.mounted === 0) problems.push("no cards mounted");
    if (run.distinct !== run.mounted) problems.push(`${run.distinct} distinct seeded cards of ${run.mounted} mounted`);
    if (!Array.isArray(run.columns) || run.columns.length === 0 || !run.columns.every((n) => count(n) && n > 0)) {
      problems.push(`blank or missing column in ${JSON.stringify(run.columns)}`);
    } else if (run.columns.reduce((a, b) => a + b, 0) !== run.mounted) problems.push("column counts do not add up");
    return problems;
  }
  const problems = [];
  if (run.anchors !== run.items) problems.push(`${run.anchors} of ${run.items} reply anchors`);
  if (run.lastShown !== true) problems.push("the scrolled reply did not render with its mentions");
  if (run.mounted > run.items) problems.push("more replies than seeded");
  return problems;
}

/** Reasons a report cannot be compared; empty when it is complete. */
export const REPORTS = { backend: "report.json", board: "board-report.json", thread: "thread-report.json" };

function fixtureProblems(name, report) {
  const problems = [];
  for (const [view, file] of Object.entries(REPORTS)) {
    const r = report?.[view];
    if (!r) continue;
    if (!/^[0-9a-f]{64}$/.test(r.fixture_digest ?? "")) problems.push(`${name}: ${file} has no fixture digest`);
    if (!r.fixture || typeof r.fixture !== "object") problems.push(`${name}: ${file} has no fixture`);
  }
  return problems;
}

export function incomplete(name, report) {
  const problems = fixtureProblems(name, report);
  const backend = report?.backend;
  if (!backend) return [...problems, `${name}: report.json missing`];
  if (!(backend.samples > 1)) problems.push(`${name}: report.json has no timing samples (set MULTICA_PERF_REPORT_DIR)`);
  for (const read of BACKEND_READS) {
    for (const size of SIZES) {
      const run = backend.runs?.find((r) => r.scenario === read && r.issues === size);
      if (!run) problems.push(`${name}: ${read}@${size} missing`);
      else if (run.samples_ns?.length !== backend.samples) problems.push(`${name}: ${read}@${size} has ${run.samples_ns?.length ?? 0} of ${backend.samples} samples`);
      else if (!(run.statements > 0)) problems.push(`${name}: ${read}@${size} recorded no statements`);
      else if (!run.statements_stable) problems.push(`${name}: ${read}@${size} statement count varied`);
    }
  }
  for (const view of UI_VIEWS) {
    const ui = report[view];
    if (!ui) {
      problems.push(`${name}: ${view}-report.json missing`);
      continue;
    }
    for (const size of SIZES) {
      const run = ui.runs?.find((r) => r.items === size);
      if (!run) problems.push(`${name}: ${view}@${size} missing`);
      else if (run.wallMs?.length !== ui.samples || !(ui.samples > 0)) problems.push(`${name}: ${view}@${size} has no samples`);
      else for (const p of invalidView(view, run)) problems.push(`${name}: ${view}@${size} ${p}`);
    }
  }
  return problems;
}

export function compareReports(base, cand) {
  const failures = [...incomplete("baseline", base), ...incomplete("candidate", cand)];
  const rows = [];
  if (failures.length) return { rows, failures };
  for (const view of Object.keys(REPORTS)) {
    if (base[view].fixture_digest !== cand[view].fixture_digest) failures.push(`${view}: fixture digest differs`);
    if (JSON.stringify(base[view].fixture) !== JSON.stringify(cand[view].fixture)) failures.push(`${view}: fixture differs`);
  }
  if (failures.length) return { rows, failures };
  for (const read of BACKEND_READS) {
    for (const size of SIZES) {
      const b = base.backend.runs.find((r) => r.scenario === read && r.issues === size);
      const c = cand.backend.runs.find((r) => r.scenario === read && r.issues === size);
      const p95 = ratio(b.p95_ns, c.p95_ns);
      const allocs = ratio(b.allocs_per_op, c.allocs_per_op);
      const notes = [];
      if (c.statements > b.statements) failures.push(`${read}@${size}: statements ${b.statements} → ${c.statements}`);
      if (p95 > ADVISORY.p95) notes.push("p95 advisory");
      if (allocs > ADVISORY.allocs) notes.push("allocs advisory");
      rows.push([read, size, `${b.statements} → ${c.statements}`, fmt(ratio(b.p50_ns, c.p50_ns)), fmt(p95), fmt(allocs), notes.join(", ")]);
    }
  }
  for (const view of UI_VIEWS) {
    for (const size of SIZES) {
      const b = base[view].runs.find((r) => r.items === size);
      const c = cand[view].runs.find((r) => r.items === size);
      const wall = ratio(median(b.wallMs), median(c.wallMs));
      if (c.mounted !== b.mounted) failures.push(`${view}@${size}: mounted ${b.mounted} → ${c.mounted}`);
      rows.push([`${view}_render`, size, `mounted ${b.mounted} → ${c.mounted}`, fmt(wall), "", "", wall > ADVISORY.wall ? "wall advisory" : ""]);
    }
  }
  return { rows, failures };
}

export function toMarkdown({ rows, failures }) {
  const lines = [
    "| Read | Size | Statements / mounted | p50 | p95 | Allocs | Note |",
    "| --- | --- | --- | --- | --- | --- | --- |",
    ...rows.map((r) => `| ${r.join(" | ")} |`),
  ];
  lines.push("", failures.length ? `FAIL\n${failures.map((f) => `- ${f}`).join("\n")}` : "PASS");
  return lines.join("\n");
}

export function loadReport(dir) {
  const read = (file) => (existsSync(join(dir, file)) ? JSON.parse(readFileSync(join(dir, file), "utf8")) : undefined);
  return Object.fromEntries(Object.entries(REPORTS).map(([view, file]) => [view, read(file)]));
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const [baseDir, candDir] = process.argv.slice(2);
  if (!baseDir || !candDir) {
    console.error("usage: compare-reports.mjs <baseline-dir> <candidate-dir>");
    process.exit(2);
  }
  const result = compareReports(loadReport(baseDir), loadReport(candDir));
  console.log(toMarkdown(result));
  process.exit(result.failures.length ? 1 : 0);
}
