import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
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
test("only E5 cutover, verification and token provisioning use the production environment", () => {
  const users = [];
  for (const name of readdirSync(workflows).filter(n => /\.ya?ml$/.test(n))) {
    for (const [id, job] of Object.entries(read(name).jobs ?? {})) {
      const environment = typeof job.environment === "string" ? job.environment : job.environment?.name;
      if (environment === "e5-production") users.push(name + ":" + id);
    }
  }
  assert.deepEqual(users.sort(), [
    "cd-deploy.yml:deploy",
    "cd-deploy.yml:verify",
    "e5-posthog-provision.yml:provision",
  ]);
});

test("E5 token provisioning requires both owners on main and uses safe dispatch defaults", () => {
  const workflow = read("e5-posthog-provision.yml");
  const { provision } = workflow.jobs;
  const { deploy } = read("cd-deploy.yml").jobs;
  assert.deepEqual(workflow.on, { workflow_dispatch: null });
  assert.deepEqual(provision.environment, deploy.environment);
  assert.deepEqual(provision.concurrency, deploy.concurrency);
  assert.deepEqual(provision["runs-on"], deploy["runs-on"]);
  assert.match(provision.if, /github.ref == 'refs\/heads\/main' && github.ref_protected/);
  const [guard, checkout, transfer] = provision.steps;
  assert.equal(checkout.with.ref, "${{ github.sha }}");
  assert.equal(transfer.env.REGION, "us");
  assert.equal(transfer.env.POSTHOG_TOKEN, "${{ secrets.E5_POSTHOG_PROJECT_TOKEN }}");
  assert.match(transfer.run, /printf '%s' "\$token" \| bash deploy\/cd\/e5\/metrics\/provision\.sh "\$REGION"/);
  const replay = (overrides) => spawnSync("bash", ["-c", guard.run], {
    encoding: "utf8",
    env: {
      PATH: process.env.PATH,
      DEPLOY_OWNERS: "other, owner",
      GITHUB_ACTOR: "owner",
      GITHUB_TRIGGERING_ACTOR: "owner",
      GITHUB_REF: "refs/heads/main",
      GITHUB_SHA: "a".repeat(40),
      ...overrides,
    },
  });
  const owner = replay({});
  assert.equal(owner.status, 0, owner.stderr);
  for (const overrides of [
    { GITHUB_ACTOR: "re-cheese-dev[bot]" },
    { GITHUB_TRIGGERING_ACTOR: "other-user" },
  ]) {
    const run = replay(overrides);
    assert.equal(run.status, 1);
    assert.match(run.stderr, /must both be allowed E5 owners/);
  }
  const branch = replay({ GITHUB_REF: "refs/heads/test" });
  assert.equal(branch.status, 1);
  assert.match(branch.stderr, /requires main and its dispatch SHA/);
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

test("E5 environment jobs never create automatic deployment records", () => {
  const { jobs } = read("cd-deploy.yml");
  for (const id of ["deploy", "verify"]) {
    assert.deepEqual(jobs[id].environment, { name: "e5-production", deployment: false },
      `${id} must keep environment access without recording the workflow SHA, including on an adopt no-op`);
  }
});

test("only a verified cutover or rollback reaches the E5 deployment recorder", () => {
  const { jobs: { deploy, record, verify } } = read("cd-deploy.yml");
  const served = "a".repeat(40);
  const cutover = new Function("steps", "needs", `return ${verify.outputs.cutover.slice(3, -2)}`);
  const admits = new Function("needs", "always", `return ${record.if.slice(3, -2)}`);
  const shouldRecord = (state, outcome, sha, rolledBack = "") => {
    const verified = cutover({ verify: { outcome } }, { deploy: { outputs: { state } } });
    return Boolean(admits({ verify: { outputs: { served: sha, cutover: String(verified), rolled_back: rolledBack } } }, () => true));
  };
  assert.equal(shouldRecord("current", "success", served), false, "adopted the already-serving candidate");
  assert.equal(shouldRecord("planned", "skipped", ""), false, "dry run");
  assert.equal(shouldRecord("", "failure", ""), false, "failed cutover without a healthy rollback");
  assert.equal(shouldRecord("deployed", "failure", ""), false, "failed readback");
  assert.equal(shouldRecord("deployed", "failure", served), false, "an earlier rollback is not this cutover");
  assert.equal(shouldRecord("deployed", "success", served), true, "verified deployment, including adopt-then-cutover");
  assert.equal(shouldRecord("", "failure", served, "true"), true, "verified rollback");
  assert.equal(record.needs, "verify");
  assert.equal(deploy.outputs.state, "${{ steps.cutover.outputs.state }}");
  assert.match(deploy.steps.find(s => s.id === "cutover")?.run, /^node scripts\/cd-deploy\.mjs cutover$/m);
  assert.equal(verify.outputs.rolled_back, "${{ steps.verify.outputs.rolled_back }}");
  assert.deepEqual(record.permissions, { deployments: "write" });
  assert.equal(record.steps[0].env.SERVED_SHA, "${{ needs.verify.outputs.served }}");
  assert.equal(record.steps[0].env.VERIFIED_CUTOVER, "${{ needs.verify.outputs.cutover }}");
});
