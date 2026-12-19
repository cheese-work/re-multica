import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { BACKEND_READS, SIZES, compareReports, loadReport } from "./compare-reports.mjs";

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
  const board = {
    samples: 1,
    runs: SIZES.map((items) => ({ items, mounted, distinct: mounted, columns: [mounted - 2, 1, 1], wallMs: [wall] })),
  };
  const thread = {
    samples: 1,
    runs: SIZES.map((items) => ({ items, mounted: items > 10 ? 0 : items, anchors: items, lastShown: true, wallMs: [wall] })),
  };
  const fixture = (view) => ({
    fixture: { view, sizes: SIZES },
    fixture_digest: createHash("sha256").update(view).digest("hex"),
  });
  return {
    backend: { samples: 2, runs, ...fixture("backend") },
    board: { ...board, ...fixture("board") },
    thread: { ...thread, ...fixture("thread") },
  };
}

test("identical complete reports pass", () => {
  assert.deepEqual(compareReports(report(), report()).failures, []);
});

test("an extra statement or mounted card fails", () => {
  const { failures } = compareReports(report(), report({ statements: 4, mounted: 1000 }));
  assert.equal(failures.length, BACKEND_READS.length * SIZES.length + SIZES.length);
});

test("a blank or unreadable large board fails", () => {
  for (const mutate of [
    (run) => { run.mounted = 0; run.distinct = 0; run.columns = [0, 0, 0]; },
    (run) => { delete run.mounted; },
    (run) => { run.mounted = 0; },
    (run) => { run.distinct = run.mounted - 1; },
    (run) => { run.columns = [30, 0, 0]; },
  ]) {
    const cand = report();
    mutate(cand.board.runs[1]);
    assert.match(compareReports(report(), cand).failures.join("\n"), /candidate: board@1000/);
    assert.match(compareReports(cand, report()).failures.join("\n"), /baseline: board@1000/);
  }
});

test("fewer mounted cards than the baseline fails", () => {
  const cand = report();
  Object.assign(cand.board.runs[1], { mounted: 3, distinct: 3, columns: [1, 1, 1] });
  assert.match(compareReports(report(), cand).failures.join("\n"), /board@1000: mounted 30 → 3/);
});

test("a thread keeps zero initial bodies but must keep anchors and the scrolled reply", () => {
  assert.deepEqual(compareReports(report(), report()).failures, []);
  for (const mutate of [(run) => { run.anchors = 0; }, (run) => { run.lastShown = false; }, (run) => { delete run.mounted; }]) {
    const cand = report();
    mutate(cand.thread.runs[1]);
    assert.match(compareReports(report(), cand).failures.join("\n"), /candidate: thread@1000/);
  }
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

test("reports must carry equal fixture digests and fixtures", () => {
  for (const view of ["backend", "board", "thread"]) {
    const missing = report();
    delete missing[view].fixture_digest;
    assert.match(compareReports(report(), missing).failures.join("\n"), new RegExp(`candidate: .*fixture digest`));

    const other = report();
    other[view].fixture_digest = "f".repeat(64);
    assert.match(compareReports(report(), other).failures.join("\n"), new RegExp(`${view}: fixture digest differs`));

    // The reviewer's replay: change a fixture field without touching the digest.
    const edited = report();
    edited[view].fixture = { ...edited[view].fixture, hot_threads: 1 };
    assert.match(compareReports(report(), edited).failures.join("\n"), new RegExp(`${view}: fixture differs`));
  }
});
