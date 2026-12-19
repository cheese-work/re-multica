import assert from "node:assert/strict";
import { test } from "node:test";
import { compareReports } from "./compare-reports.mjs";

const run = (statements, p95 = 1000, allocs = 100) => ({
  scenario: "pull_request_summaries",
  issues: 1000,
  statements,
  p50_ns: 500,
  p95_ns: p95,
  allocs_per_op: allocs,
});
const board = (mountedCards, wall = 100) => ({ runs: [{ issues: 1000, mountedCards, wallMs: [wall] }] });
const report = (r, b) => ({ backend: { runs: [r] }, board: b });

test("identical reports pass", () => {
  const { failures } = compareReports(report(run(3), board(30)), report(run(3), board(30)));
  assert.deepEqual(failures, []);
});

test("an extra statement or mounted card fails", () => {
  const { failures } = compareReports(report(run(3), board(30)), report(run(1003), board(1000)));
  assert.equal(failures.length, 2);
});

test("slower timing is advisory only", () => {
  const { failures, rows } = compareReports(report(run(3), board(30)), report(run(3, 5000, 300), board(30, 900)));
  assert.deepEqual(failures, []);
  assert.match(rows[0][6], /p95 advisory, allocs advisory/);
  assert.match(rows[1][6], /wall advisory/);
});
