import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { parse } from "yaml";

const ci = parse(readFileSync(new URL("../.github/workflows/ci.yml", import.meta.url), "utf8"));
const job = ci.jobs["frontend-views-test"];

test("views installs its full dependency closure and root tools, with the frozen lockfile", () => {
  const install = job.steps.find((step) => step.name === "Install dependencies").run;
  assert.equal(install, "pnpm install --frozen-lockfile --filter '@multica/views...' --filter multica");
});

test("scoped installation retains all five shards and the existing guarded test entry points", () => {
  assert.deepEqual(job.strategy.matrix.include, [1, 2, 3, 4, 5].map((index) => ({ index, total: 5 })));
  assert.equal(job.strategy["fail-fast"], false);
  assert.equal(job.env.MULTICA_PERF_GUARD, "1");
  const run = job.steps.find((step) => step.name.startsWith("Test views shard")).run;
  assert.ok(run.includes("node scripts/run-views-tests-pr.mjs"));
  assert.ok(run.includes("pnpm exec turbo test --filter='@multica/views'"));
  assert.ok(run.includes("--shard=${{ matrix.index }}/${{ matrix.total }}"));
  assert.ok(ci.jobs.frontend.needs.includes("frontend-views-test"));
});
