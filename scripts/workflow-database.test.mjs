import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import test from "node:test";
import { parse } from "yaml";
import { parseListedTests, partitionShardTests } from "./test-go-handler-shard.mjs";

const workflows = new URL("../.github/workflows/", import.meta.url);
const read = (name) => parse(readFileSync(new URL(name, workflows), "utf8"));

// Regular, handler and migration groups include DB-backed suites; agent is DB-free.
// Check the parsed environment at the call site, rather than matching nearby text.
test("workflow Go suite calls explicitly configure DATABASE_URL", () => {
  let calls = 0;
  for (const name of readdirSync(workflows).filter((name) => /\.ya?ml$/.test(name))) {
    const workflow = read(name);
    for (const [jobName, job] of Object.entries(workflow.jobs)) {
      for (const step of job.steps ?? []) {
        if (!/\bscripts\/test-go\.sh\b/.test(step.run ?? "")) continue;
        if (/--only\s+agent\b/.test(step.run)) continue;
        calls++;
        const env = { ...workflow.env, ...job.env, ...step.env };
        assert.ok(typeof env.DATABASE_URL === "string" && env.DATABASE_URL.trim(),
          `${name}:${jobName}:${step.name} must explicitly set DATABASE_URL`);
      }
    }
  }
  assert.ok(calls > 0, "must inspect at least one suite call");
});

test("release verification migrates its disposable Postgres before testing", () => {
  const { jobs: { verify } } = read("release.yml");
  const postgres = verify.services?.postgres;
  assert.match(postgres?.image ?? "", /^pgvector\/pgvector:/);
  assert.match(postgres.options, /pg_isready/);
  assert.ok(postgres.ports.includes("5432:5432"));
  const url = new URL(verify.env.DATABASE_URL);
  assert.equal(url.hostname, "localhost");
  assert.equal(url.port, "5432");
  assert.equal(url.username, postgres.env.POSTGRES_USER);
  assert.equal(url.password, postgres.env.POSTGRES_PASSWORD);
  assert.equal(url.pathname, `/${postgres.env.POSTGRES_DB}`);
  const migrate = verify.steps.findIndex((step) => /go run \.\/cmd\/migrate up/.test(step.run ?? ""));
  const suite = verify.steps.findIndex((step) => /scripts\/test-go\.sh/.test(step.run ?? ""));
  assert.ok(migrate >= 0 && migrate < suite, "migrate before the suite");
  assert.equal(verify.steps[migrate]["working-directory"], "server");
});

// Validate the deployed matrix against actual handler test names: a stale total
// or missing index must fail here rather than silently omitting part of CI.
test("handler shard matrix covers every test exactly once within its runner budget", () => {
  const matrix = read("ci.yml").jobs["backend-handler-tests"].strategy.matrix.include;
  assert.ok(matrix.length > 0 && matrix.length <= 2, "handler runner budget is at most two shards");
  const dir = new URL("../server/internal/handler/", import.meta.url);
  const names = parseListedTests(readdirSync(dir).filter((name) => name.endsWith("_test.go"))
    .flatMap((name) => [...readFileSync(new URL(name, dir), "utf8").matchAll(/^func (Test[A-Za-z0-9_]+)\(/gm)]
      .map((match) => match[1])).join("\n"));
  assert.ok(names.length > 0, "must discover the handler tests");
  const assigned = matrix.flatMap(({ index, total }) => partitionShardTests(names, index, total));
  assert.deepEqual(assigned.sort(), names, "matrix must run every handler test exactly once");
});

// Maintenance must not advertise the workflow SHA as a live deployment.
test("only E5 cutover and verification jobs use the production environment", () => {
  const users = [];
  for (const name of readdirSync(workflows).filter(n => /\.ya?ml$/.test(n))) {
    for (const [id, job] of Object.entries(read(name).jobs ?? {})) {
      const environment = typeof job.environment === "string" ? job.environment : job.environment?.name;
      if (environment === "e5-production") users.push(name + ":" + id);
    }
  }
  assert.deepEqual(users.sort(), ["cd-deploy.yml:deploy", "cd-deploy.yml:verify"]);
});

test("scheduled policy renewal keeps host access without recording a deployment", () => {
  const { jobs } = read("cd-deploy.yml");
  const renew = jobs["renew-policy"];
  assert.equal(renew.environment, undefined);
  assert.deepEqual(renew["runs-on"], jobs.plan["runs-on"]);
  assert.deepEqual(renew.concurrency, jobs.deploy.concurrency);
  assert.match(renew.if, /github.event_name == 'schedule'/);
  assert.match(renew.if, /needs.deploy.result == 'skipped'/);
  assert.match(renew.if, /needs.verify.result == 'skipped'/);
  const step = renew.steps.find(s => s.run?.includes("daemon-release.mjs"));
  assert.equal(step.env.HOST_CONFIG, jobs.plan.steps.find(s => s.id === "plan").env.HOST_CONFIG);
  assert.equal(step.run, 'node scripts/daemon-release.mjs "$HOST_CONFIG" --renew');
});

// Adoption can continue into a real cutover; only dry runs must suppress deployment records.
test("E5 dry runs suppress deployment records while real deploys including adoption retain them", () => {
  const { jobs } = read("cd-deploy.yml");
  for (const id of ["deploy", "verify"]) {
    const environment = jobs[id].environment;
    assert.equal(typeof environment === "string" ? environment : environment?.name, "e5-production", `${id} retains environment secrets and variables`);
    assert.equal(environment.deployment, "${{ !inputs.dry_run }}",
      `${id} must suppress dry runs, including dry-run adoption, but record real adopt cutovers`);
  }
});
