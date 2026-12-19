import assert from "node:assert/strict";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { BACKEND_READS, SIZES, UI_VIEWS, compareReports, loadReport } from "./compare-reports.mjs";

function report({ statements = 3, p95 = 1000, allocs = 100, mounted = 30, wall = 100 } = {}) {
  const runs = BACKEND_READS.flatMap((scenario) =>
    SIZES.map((issues) => ({
      scenario,
      issues,
      statements,
      statements_stable: true,
      samples_ns: [p95, p95],
      p50_ns: 500,
      p95_ns: p95,
      allocs_per_op: allocs,
    })),
  );
  const ui = { samples: 1, runs: SIZES.map((items) => ({ items, mounted, wallMs: [wall] })) };
  return { backend: { samples: 2, runs }, ...Object.fromEntries(UI_VIEWS.map((v) => [v, ui])) };
}

test("identical complete reports pass", () => {
  assert.deepEqual(compareReports(report(), report()).failures, []);
});

test("an extra statement or mounted row fails", () => {
  const { failures } = compareReports(report(), report({ statements: 4, mounted: 1000 }));
  assert.equal(failures.length, BACKEND_READS.length * SIZES.length + UI_VIEWS.length * SIZES.length);
});

test("slower timing is advisory only", () => {
  const { failures, rows } = compareReports(report(), report({ p95: 5000, allocs: 300, wall: 900 }));
  assert.deepEqual(failures, []);
  assert.match(rows[0][6], /p95 advisory, allocs advisory/);
  assert.match(rows.at(-1)[6], /wall advisory/);
});

test("empty, skipped or unsampled reports fail instead of passing", () => {
  const empty = mkdtempSync(join(tmpdir(), "perf-empty-"));
  assert.ok(compareReports(loadReport(empty), loadReport(empty)).failures.length > 0);

  const noRuns = report();
  noRuns.backend.runs = [];
  assert.match(compareReports(report(), noRuns).failures.join("\n"), /candidate: board_list@10 missing/);

  const guardOnly = report();
  guardOnly.backend.samples = 1;
  assert.match(compareReports(guardOnly, report()).failures.join("\n"), /no timing samples/);

  const noThread = report();
  delete noThread.thread;
  assert.match(compareReports(report(), noThread).failures.join("\n"), /thread-report.json missing/);

  const dir = mkdtempSync(join(tmpdir(), "perf-partial-"));
  writeFileSync(join(dir, "report.json"), JSON.stringify(report().backend));
  assert.match(compareReports(report(), loadReport(dir)).failures.join("\n"), /board-report.json missing/);
});
