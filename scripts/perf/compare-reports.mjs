#!/usr/bin/env node
// Compares two regression-guard report directories built from the same
// fixtures. Statement counts and mounted cards are exact, so any increase
// fails. Timing and allocation ratios are advisory: they are flagged above the
// thresholds but never fail, because shared machines move absolute clocks.
// Usage: node scripts/perf/compare-reports.mjs <baseline-dir> <candidate-dir>
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

export const ADVISORY = { p95: 1.5, allocs: 1.2, boardWall: 1.5 };

const ratio = (a, b) => (a > 0 ? b / a : 1);
const fmt = (r) => `${r.toFixed(2)}x`;

export function compareReports(base, cand) {
  const rows = [];
  const failures = [];
  const key = (r) => `${r.scenario}@${r.issues}`;
  const baseRuns = new Map(base.backend.runs.map((r) => [key(r), r]));
  for (const c of cand.backend.runs) {
    const b = baseRuns.get(key(c));
    if (!b) {
      rows.push([c.scenario, c.issues, `— → ${c.statements}`, "new", "", "", ""]);
      continue;
    }
    const p95 = ratio(b.p95_ns, c.p95_ns);
    const allocs = ratio(b.allocs_per_op, c.allocs_per_op);
    const notes = [];
    if (c.statements > b.statements) failures.push(`${key(c)}: statements ${b.statements} → ${c.statements}`);
    if (p95 > ADVISORY.p95) notes.push("p95 advisory");
    if (allocs > ADVISORY.allocs) notes.push("allocs advisory");
    rows.push([
      c.scenario,
      c.issues,
      `${b.statements} → ${c.statements}`,
      fmt(ratio(b.p50_ns, c.p50_ns)),
      fmt(p95),
      fmt(allocs),
      notes.join(", "),
    ]);
  }
  const boardBase = new Map(base.board.runs.map((r) => [r.issues, r]));
  for (const c of cand.board.runs) {
    const b = boardBase.get(c.issues);
    if (!b) continue;
    const median = (xs) => [...xs].sort((x, y) => x - y)[Math.floor(xs.length / 2)];
    const wall = ratio(median(b.wallMs), median(c.wallMs));
    if (c.mountedCards > b.mountedCards) failures.push(`board@${c.issues}: mounted cards ${b.mountedCards} → ${c.mountedCards}`);
    rows.push([
      "board_render",
      c.issues,
      `cards ${b.mountedCards} → ${c.mountedCards}`,
      fmt(wall),
      "",
      "",
      wall > ADVISORY.boardWall ? "wall advisory" : "",
    ]);
  }
  return { rows, failures };
}

export function toMarkdown({ rows, failures }) {
  const lines = [
    "| Read | Issues | Statements / cards | p50 | p95 | Allocs | Note |",
    "| --- | --- | --- | --- | --- | --- | --- |",
    ...rows.map((r) => `| ${r.join(" | ")} |`),
  ];
  lines.push("", failures.length ? `FAIL\n${failures.map((f) => `- ${f}`).join("\n")}` : "PASS");
  return lines.join("\n");
}

function load(dir) {
  return {
    backend: JSON.parse(readFileSync(join(dir, "report.json"), "utf8")),
    board: JSON.parse(readFileSync(join(dir, "board-report.json"), "utf8")),
  };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const [baseDir, candDir] = process.argv.slice(2);
  if (!baseDir || !candDir) {
    console.error("usage: compare-reports.mjs <baseline-dir> <candidate-dir>");
    process.exit(2);
  }
  const result = compareReports(load(baseDir), load(candDir));
  console.log(toMarkdown(result));
  process.exit(result.failures.length ? 1 : 0);
}
