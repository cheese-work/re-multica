import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { parse } from "yaml";

const ci = parse(readFileSync(new URL("../.github/workflows/ci.yml", import.meta.url), "utf8"));
const job = ci.jobs["frontend-views-test"];

test("views matrix covers each shard exactly once within its runner budget", () => {
  const matrix = job.strategy.matrix.include;
  assert.ok(matrix.length > 0 && matrix.length <= 4, "views runner budget is at most four shards");
  assert.deepEqual(matrix.map(({ index }) => index).sort((a, b) => a - b),
    Array.from({ length: matrix.length }, (_, i) => i + 1), "shard indices must be complete and unique");
  for (const { total } of matrix) assert.equal(total, matrix.length, "total must match the complete matrix");
  assert.equal(job.strategy["fail-fast"], false);
  assert.ok(ci.jobs.frontend.needs.includes("frontend-views-test"));
});

test("views commands and cache namespace use the same matrix partition", () => {
  const run = job.steps.find((step) => step.name === "Test views shard ${{ matrix.index }}/${{ matrix.total }}").run;
  assert.ok(run.includes('--shard "${{ matrix.index }}/${{ matrix.total }}"'));
  assert.ok(run.includes("--shard=${{ matrix.index }}/${{ matrix.total }}"));
  assert.ok(run.includes("turbo test --filter='@multica/views'"));
  assert.equal(job.env.MULTICA_PERF_GUARD, "1");
  const restore = job.steps.find((step) => step.name === "Restore turbo cache");
  const save = job.steps.find((step) => step.name === "Save turbo cache");
  assert.equal(restore.with.key, save.with.key);
  assert.ok(restore.with.key.includes("${{ matrix.index }}-of-${{ matrix.total }}"));
  assert.ok(restore.with["restore-keys"].includes("${{ matrix.index }}-of-${{ matrix.total }}"));
});
