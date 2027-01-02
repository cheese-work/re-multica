import assert from "node:assert/strict";
import { execFile, execFileSync, spawnSync } from "node:child_process";
import { readdirSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync, mkdirSync, symlinkSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const mod = await import(process.env.CD_DEPLOY_MODULE ?? "./cd-deploy.mjs");
const { authorize, merger, qualification, admit, cutover, slot, candidate, slotResult, IMAGE_INPUTS } = mod;
const repoFile = (p) => fileURLToPath(new URL(`../${p}`, import.meta.url));

const SHA = "e".repeat(40);
const VER = "0.17.1-20261222-0940";
const dg = (c) => `sha256:${c.repeat(64)}`;

const sched = (over = {}) => ({
  GITHUB_REPOSITORY: "acme/fork",
  TRUSTED_REPOSITORY: "acme/fork",
  GITHUB_REF: "refs/heads/main",
  GITHUB_REF_PROTECTED: "true",
  GITHUB_EVENT_NAME: "schedule",
  SCHEDULE: "on",
  GITHUB_SHA: "f".repeat(40),
  SLOT_SHA: SHA,
  GITHUB_ACTOR: "owner",
  GITHUB_TRIGGERING_ACTOR: "owner",
  GITHUB_RUN_ATTEMPT: "1",
  GITHUB_RUN_ID: "77",
  DEPLOY_OWNERS: "owner",
  DEPLOY_ACTORS: "ops",
  ...over,
});
const manual = (over = {}) => sched({ GITHUB_EVENT_NAME: "workflow_dispatch", DISPATCH_SHA: SHA, GITHUB_ACTOR: "ops", GITHUB_TRIGGERING_ACTOR: "ops", ...over });

// ---- authorize: who may deploy which commit ----

test("a manual run can pin the workflow commit independently of the candidate", () => {
  const env = manual({ WORKFLOW_SHA: sched().GITHUB_SHA, ADOPT: "true" });
  assert.deepEqual(authorize(env), { sha: SHA, deploy: "true", notice: "" });
  assert.throws(() => authorize({ ...env, GITHUB_SHA: SHA }), /workflow_sha .* does not match GITHUB_SHA/);
  assert.throws(() => authorize({ ...env, WORKFLOW_SHA: env.WORKFLOW_SHA.slice(0, 7), ADOPT: "false" }), /workflow_sha must be a full lowercase commit SHA/);
});

test("manual adoption requires a workflow commit", () => {
  for (const WORKFLOW_SHA of [undefined, ""]) {
    assert.throws(() => authorize(manual({ ADOPT: "true", WORKFLOW_SHA })), /workflow_sha is required with adopt/);
  }
  assert.equal(authorize(manual({ ADOPT: "false", WORKFLOW_SHA: "" })).deploy, "true");
});

test("automated slots ignore manual workflow inputs", () => {
  for (const GITHUB_EVENT_NAME of ["schedule", "workflow_run"]) {
    assert.equal(authorize(sched({ GITHUB_EVENT_NAME, WORKFLOW_SHA: "short", ADOPT: "true" }), "owner").deploy, "true");
  }
});

test("a scheduled run deploys the main commit an owner merged", () => {
  assert.deepEqual(authorize(sched(), "owner"), { sha: SHA, deploy: "true", notice: "" });
});

test("a slot takes its own commit, never the head of main, from a timer or a finished CI run", () => {
  assert.equal(authorize(sched({ GITHUB_EVENT_NAME: "workflow_run", GITHUB_ACTOR: "agent", GITHUB_TRIGGERING_ACTOR: "other" }), "owner").sha, SHA);
  assert.throws(() => authorize(sched({ SLOT_SHA: "" }), "owner"), /not a full lowercase commit SHA/);
});

test("slots are off until the schedule variable is on; manual runs do not need it", () => {
  for (const SCHEDULE of ["", undefined, "off", "true"]) assert.throws(() => authorize(sched({ SCHEDULE }), "owner"), /the schedule is off/);
  assert.equal(authorize(manual({ SCHEDULE: "" })).deploy, "true");
});

test("a scheduled run stops with a one-click notice when an agent merged the commit", () => {
  const r = authorize(sched(), "agent-bot[bot]");
  assert.equal(r.deploy, "false");
  assert.match(r.notice, /merged by agent-bot\[bot\], not an owner/);
  assert.match(r.notice, /an allowed actor runs: gh run rerun 77 -R acme\/fork$/);
  assert.equal(authorize(sched({ GITHUB_RUN_ATTEMPT: "2", GITHUB_TRIGGERING_ACTOR: "ops" }), "agent-bot[bot]").deploy, "true", "an allowed actor's rerun is the approval");
  assert.throws(() => authorize(sched({ GITHUB_RUN_ATTEMPT: "2", GITHUB_TRIGGERING_ACTOR: "agent-bot[bot]" }), "agent-bot[bot]"), /may not rerun/);
  assert.equal(authorize(sched(), "").deploy, "false", "a commit without a merged pull request never auto-deploys");
});

test("a manual run deploys only for listed actors, including the rerun initiator", () => {
  assert.equal(authorize(manual()).deploy, "true");
  assert.equal(authorize(manual({ GITHUB_ACTOR: "owner", GITHUB_TRIGGERING_ACTOR: "owner" })).deploy, "true");
  assert.throws(() => authorize(manual({ GITHUB_ACTOR: "agent", GITHUB_TRIGGERING_ACTOR: "agent" })), /actor agent may not start or rerun/);
  assert.throws(() => authorize(manual({ GITHUB_TRIGGERING_ACTOR: "agent", GITHUB_RUN_ATTEMPT: "2" })), /actor agent may not start or rerun/);
});

test("a scheduled rerun needs a listed initiator", () => {
  assert.throws(() => authorize(sched({ GITHUB_RUN_ATTEMPT: "2", GITHUB_TRIGGERING_ACTOR: "agent" }), "owner"), /actor agent may not rerun/);
  assert.equal(authorize(sched({ GITHUB_RUN_ATTEMPT: "2", GITHUB_TRIGGERING_ACTOR: "ops" }), "owner").deploy, "true");
});

test("deployment is off until configured and refuses untrusted repositories, refs and events", () => {
  assert.throws(() => authorize(sched({ TRUSTED_REPOSITORY: "" }), "owner"), /deployment is off/);
  assert.throws(() => authorize(sched({ GITHUB_REPOSITORY: "evil/fork" }), "owner"), /untrusted repository evil\/fork/);
  assert.throws(() => authorize(sched({ GITHUB_REF: "refs/heads/dev" }), "owner"), /untrusted ref refs\/heads\/dev/);
  assert.throws(() => authorize(sched({ GITHUB_REF_PROTECTED: "false" }), "owner"), /main is not protected/);
  assert.throws(() => authorize(sched({ GITHUB_EVENT_NAME: "push" }), "owner"), /untrusted event push/);
  assert.throws(() => authorize(sched({ DEPLOY_OWNERS: "" }), "owner"), /DEPLOY_OWNERS is empty/);
  assert.throws(() => authorize(manual({ DISPATCH_SHA: "abc123" })), /not a full lowercase commit SHA/);
});

// ---- GitHub reads (fake HTTP at the API boundary) ----

const api = (routes) => async (url) => {
  const path = url.replace("https://api.test/repos/acme/fork/", "");
  return path in routes ? { ok: true, json: async () => routes[path] } : { ok: false, status: 404 };
};
const ghEnv = { GITHUB_API_URL: "https://api.test", GITHUB_REPOSITORY: "acme/fork", GH_TOKEN: "t" };

test("a slot starts at 06:17, 14:17 and 22:17 ICT, however late the run is", () => {
  const at = (iso) => new Date(slot(Date.parse(iso))).toISOString();
  assert.equal(at("2026-12-23T23:16:59Z"), "2026-12-23T15:17:00.000Z");
  assert.equal(at("2026-12-23T23:17:00Z"), "2026-12-23T23:17:00.000Z");
  assert.equal(at("2026-12-24T07:16:00Z"), "2026-12-23T23:17:00.000Z");
  assert.equal(at("2026-12-24T07:17:00Z"), "2026-12-24T07:17:00.000Z");
  assert.equal(at("2026-12-24T15:17:00Z"), "2026-12-24T15:17:00.000Z");
});

const MAIN_CI = "actions/workflows/ci.yml/runs?branch=main&event=push&status=success&per_page=100";
// Serves cd-deploy.yml runs by their `created` filter, like GitHub.
const slotApi = (created_at, ci, earlier = [], jobs = {}, routes = {}) => async (url) => {
  const attempt = url.match(/actions\/runs\/(\d+)\/attempts\/(\d+)\/jobs\?per_page=100$/);
  const run = ci.find((entry) => entry.id === Number(attempt?.[1]));
  if (run) {
    const names = run.gatesByAttempt?.[attempt[2]] ?? ["backend", "frontend"];
    const jobs = names.map((name) => ({
      name, head_sha: run.head_sha, conclusion: run.light ? "skipped" : "success",
    }));
    return { ok: true, json: async () => ({ jobs }) };
  }
  if (url.endsWith("actions/runs/77/attempts/1/jobs?per_page=100")) return api({ "actions/runs/77/attempts/1/jobs?per_page=100": { jobs: [] } })(url);
  const historical = url.match(/actions\/runs\/(\d+)\/jobs\?per_page=100$/);
  if (historical) return { ok: true, json: async () => ({ jobs: jobs[historical[1]] ?? [] }) };
  const path = new URL(url);
  if (path.pathname.endsWith("/cd-deploy.yml/runs")) {
    const query = path.searchParams;
    const [from, until] = query.get("created").replace(/^>=/, "").split("..");
    const start = Date.parse(from);
    const end = until ? Date.parse(until) : Infinity;
    const status = query.get("status");
    const all = earlier.filter((r) => Date.parse(r.created_at) >= start && Date.parse(r.created_at) <= end && (!status || r.conclusion === status));
    const size = Number(query.get("per_page"));
    const offset = (Number(query.get("page") ?? 1) - 1) * size;
    return { ok: true, json: async () => ({ total_count: all.length, workflow_runs: all.slice(offset, offset + size) }) };
  }
  return api({ "actions/runs/77": { created_at }, [MAIN_CI]: { workflow_runs: ci },
    "deployments?environment=e5-production&per_page=4": [],
    ...Object.fromEntries(ci.map(({ head_sha }) => [
      `actions/artifacts?per_page=100&name=cd-closed-${head_sha}`, { artifacts: [] },
    ])),
    ...routes })(url);
};
test("a retry takes the newest main commit green when it starts", async () => {
  const run = { id: 50, event: "workflow_run", conclusion: "failure", created_at: "2026-12-24T07:18:00Z" };
  const green = (n, updated_at, head_sha) => ({ id: n, run_attempt: 1, run_number: n, updated_at, head_sha });
  const newer = "4".repeat(40);
  const runs = [green(4, "2026-12-24T07:19:00Z", newer), green(3, "2026-12-24T07:10:00Z", SHA)];
  const jobs = { 50: [slotReport(SHA, "Safe to retry")] }; // migration approval stopped the first attempt
  const result = await candidate({ ...ghEnv, GITHUB_RUN_ID: "77", GITHUB_RUN_ATTEMPT: "1" },
    slotApi("2026-12-24T07:20:00Z", runs, [run], jobs));
  assert.equal(result.sha, newer);
  assert.equal(result.tried, false);
});

const slotReport = (sha, step) => ({
  name: `slot ${sha}`, conclusion: ["Slot shipped", "Slot satisfied"].includes(step) ? "success" : "failure",
  steps: step ? [{ name: step, conclusion: "success" }] : [],
});

test("three approval stops leave room for a newer green SHA to ship", async () => {
  // Build the history with the same classifier that writes the workflow's outcome.
  const state = slotResult({ plan: "approval", deploy: "skipped" }).state;
  const marker = state === "approval" ? "Approval required" : "Safe to retry";
  const earlier = [50, 51, 52].map((id) => ({
    id, event: "workflow_run", conclusion: "failure", created_at: "2026-12-24T07:20:00Z",
  }));
  const jobs = Object.fromEntries(earlier.map(({ id }) => [id, [slotReport(SHA, marker)]]));
  const green = { id: 1, run_attempt: 1, run_number: 1, head_sha: SHA, updated_at: "2026-12-24T07:10:00Z" };
  const newer = { ...green, id: 2, run_number: 2, head_sha: "4".repeat(40), updated_at: "2026-12-24T07:24:00Z" };
  const env = { ...ghEnv, GITHUB_RUN_ID: "77", GITHUB_RUN_ATTEMPT: "1" };
  const take = (ci) => candidate(env, slotApi("2026-12-24T07:40:00Z", ci, earlier, jobs));
  assert.deepEqual(await take([newer, green]), { sha: newer.head_sha, tried: false });
  assert.equal((await take([green])).notice.includes("still needs approval"), true);
});

test("more than 1000 old no-op runs stay green with bounded API reads", async () => {
  const ci = [{ id: 1, run_attempt: 1, run_number: 1, head_sha: SHA, updated_at: "2026-12-20T07:10:00Z" }];
  const earlier = Array.from({ length: 1053 }, (_, i) => ({
    id: 100 + i, event: "workflow_run", conclusion: "success", created_at: "2026-12-23T07:20:00Z",
  }));
  // These ticks skipped authorization because there was nothing new to deploy.
  const request = slotApi("2026-12-24T07:40:00Z", ci, earlier);
  let calls = 0;
  const take = async (deployments = [], state = "success", runCreated = "2026-12-24T07:20:00Z") => {
    calls = 0;
    return candidate({ ...ghEnv, GITHUB_RUN_ID: "77", GITHUB_RUN_ATTEMPT: "1" }, (url) => {
      assert.ok(++calls <= 16, `quiet main used ${calls} API reads`);
      if (url.endsWith("deployments?environment=e5-production&per_page=4")) {
        return { ok: true, json: async () => deployments };
      }
      if (url.endsWith("deployments/1/statuses?per_page=1")) {
        return { ok: true, json: async () => [{ state, log_url: "https://github.com/acme/fork/actions/runs/50/job/5" }] };
      }
      if (url.endsWith("actions/runs/50")) {
        return { ok: true, json: async () => ({ created_at: runCreated }) };
      }
      return request(url);
    });
  };
  assert.deepEqual(await take(), { sha: SHA, tried: false });
  assert.equal(slotResult({ plan: "unchanged" }).state, "satisfied");
  const inSlot = [{ id: 1, created_at: "2026-12-24T07:30:00Z" }];
  assert.deepEqual(await take(inSlot), { sha: SHA, tried: true });
  assert.deepEqual(await take(inSlot, "failure"), { sha: SHA, tried: false });
  assert.deepEqual(await take(inSlot, "success", "2026-12-24T07:10:00Z"), { sha: SHA, tried: false });
});

test("a newer successful push with skipped gates is not green for deployment", async () => {
  const updated_at = "2026-12-24T07:10:00Z";
  const runs = [
    { id: 2, run_attempt: 1, run_number: 2, head_sha: "2".repeat(40), updated_at, light: true },
    { id: 1, run_attempt: 1, run_number: 1, head_sha: SHA, updated_at },
  ];
  const take = (ci) => candidate({ ...ghEnv, GITHUB_RUN_ID: "77" }, slotApi("2026-12-24T07:20:00Z", ci));
  assert.equal((await take(runs)).sha, SHA);
  await assert.rejects(take(runs.slice(0, 1)), /no main commit had green CI/);
});

test("a failed-job rerun reuses validation from the same push and SHA", async () => {
  const ci = [{
    id: 1, run_attempt: 2, run_number: 1, head_sha: SHA, updated_at: "2026-12-24T07:10:00Z",
    gatesByAttempt: { 1: ["frontend"], 2: ["backend"] },
  }];
  const take = () => candidate({ ...ghEnv, GITHUB_RUN_ID: "77" }, slotApi("2026-12-24T07:20:00Z", ci));
  assert.equal((await take()).sha, SHA);
  ci[0].gatesByAttempt[1] = [];
  await assert.rejects(take(), /no main commit had green CI/);
});

test("a pull failure can retry within the slot; health failure and rollback close it", async () => {
  const ci = [{ id: 1, run_attempt: 1, run_number: 1, head_sha: SHA, updated_at: "2026-12-24T07:10:00Z" }];
  const env = { ...ghEnv, GITHUB_RUN_ID: "77", GITHUB_RUN_ATTEMPT: "1" };
  const run = { id: 50, event: "workflow_run", conclusion: "failure", created_at: "2026-12-24T07:20:00Z" };
  const take = (jobs, earlier = [run], created = "2026-12-24T07:40:00Z") =>
    candidate(env, slotApi(created, ci, earlier, jobs));
  assert.equal((await take({ 50: [slotReport(SHA, "Safe to retry")] })).tried, false);
  assert.equal((await take({ 50: [slotReport(SHA, "Baseline blocked")] })).tried, false);
  assert.equal((await take({ 50: [slotReport(SHA)] })).tried, true);
  assert.equal((await take({ 50: [{ name: `deploy ${SHA}`, conclusion: "failure" }] }, [run], "2026-12-24T15:40:00Z")).tried, true);
  const legacyVerifyFailure = [{ name: `deploy ${SHA}`, conclusion: "success" }, { name: "verify", conclusion: "failure" }];
  assert.match((await take({ 50: legacyVerifyFailure })).stop, /outcome is unknown/);
  const exhausted = [run, { ...run, id: 51 }, { ...run, id: 52 }];
  const safe = Object.fromEntries(exhausted.map(({ id }) => [id, [slotReport(SHA, "Safe to retry")]]));
  assert.equal((await take(safe, exhausted)).tried, true);
});

test("closed-gate runs leave the slot retry budget intact", async () => {
  const ci = [{ id: 1, run_attempt: 1, run_number: 1, head_sha: SHA, updated_at: "2026-12-24T07:10:00Z" }];
  const created_at = "2026-12-24T07:20:00Z";
  const failed = [50, 51].map((id) => ({ id, event: "schedule", conclusion: "failure", created_at }));
  const gated = [
    { id: 52, event: "workflow_run", conclusion: "success", created_at },
    { id: 53, event: "schedule", conclusion: "cancelled", created_at },
  ];
  const jobs = {
    50: [slotReport(SHA, "Safe to retry")],
    51: [slotReport(SHA, "Safe to retry")],
    52: [{ name: "explain-gate", conclusion: "success" }],
    53: [{ name: "explain-gate", conclusion: "cancelled" }],
  };
  const env = { ...ghEnv, GITHUB_RUN_ID: "77", GITHUB_RUN_ATTEMPT: "1" };
  assert.deepEqual(await candidate(env, slotApi("2026-12-24T07:40:00Z", ci, [...gated, ...failed], jobs)), { sha: SHA, tried: false });
});

test("25 stop ticks after three pull failures leave the next slot free to retry", async () => {
  const ci = [{ id: 1, run_attempt: 1, run_number: 1, head_sha: SHA, updated_at: "2026-12-24T07:10:00Z" }];
  const created_at = "2026-12-24T07:20:00Z";
  const failures = [50, 51, 52].map((id) => ({ id, event: "schedule", conclusion: "failure", created_at }));
  const jobs = Object.fromEntries(failures.map(({ id }) => [id, [slotReport(SHA, "Safe to retry")]]));
  const env = { ...ghEnv, GITHUB_RUN_ID: "77", GITHUB_RUN_ATTEMPT: "1" };
  const take = (time, history = failures) => candidate(env, slotApi(time, ci, history, jobs));
  const ticks = [];
  for (let i = 0; i < 25; i++) {
    const result = await take("2026-12-24T07:40:00Z", [...ticks, ...failures]);
    assert.equal(result.tried, true);
    ticks.unshift({ id: 100 + i, event: "schedule", conclusion: result.stop && !result.reportedBy ? "failure" : "success", created_at });
  }
  assert.deepEqual(await take("2026-12-24T15:40:00Z", [...ticks, ...failures]), { sha: SHA, tried: false });
  assert.ok(ticks.every(({ conclusion }) => conclusion === "success"));
});

test("a repair can ship in the next slot and the SHA that failed health stays closed", async () => {
  const green = { id: 1, run_attempt: 1, run_number: 1, head_sha: SHA, updated_at: "2026-12-24T07:10:00Z" };
  const repair = { ...green, id: 2, run_number: 2, head_sha: "4".repeat(40), updated_at: "2026-12-24T07:35:00Z" };
  const failed = { id: 50, event: "schedule", conclusion: "failure", created_at: "2026-12-24T07:20:00Z" };
  const jobs = { 50: [slotReport(SHA)] };
  const marks = {
    [`actions/artifacts?per_page=100&name=cd-closed-${SHA}`]: { artifacts: [{ name: `cd-closed-${SHA}`, expired: false,
      workflow_run: { id: 50, head_branch: "main", repository_id: 9, head_repository_id: 9 } }] },
    "actions/runs/50": { path: ".github/workflows/cd-deploy.yml", event: "schedule", head_branch: "main", repository: { full_name: "acme/fork" } },
  };
  const env = { ...ghEnv, GITHUB_RUN_ID: "77", GITHUB_RUN_ATTEMPT: "1" };
  const take = (time, ci, history) => candidate(env, slotApi(time, ci, history, jobs, marks));
  const ticks = [];
  for (let i = 0; i < 25; i++) {
    const result = await take("2026-12-24T07:40:00Z", [repair, green], [...ticks, failed]);
    assert.equal(result.tried, true);
    ticks.unshift({ ...failed, id: 100 + i, conclusion: result.stop && !result.reportedBy ? "failure" : "success" });
  }
  assert.deepEqual(await take("2026-12-24T15:40:00Z", [repair, green], [...ticks, failed]), { sha: repair.head_sha, tried: false });
  const shipped = { ...failed, id: 51, conclusion: "success", created_at: "2026-12-24T15:45:00Z" };
  jobs[51] = [slotReport(repair.head_sha, "Slot shipped")];
  assert.deepEqual(await take("2026-12-24T15:50:00Z", [repair, green], [shipped]), { sha: repair.head_sha, tried: true });
  assert.match((await take("2026-12-24T23:40:00Z", [green], [shipped])).stop, /failed after cutover began/);
});

test("already current stays green and does not try the same SHA again", async () => {
  const ci = [{ id: 1, run_attempt: 1, run_number: 1, head_sha: SHA, updated_at: "2026-12-24T07:10:00Z" }];
  const run = { id: 50, event: "schedule", conclusion: "success", created_at: "2026-12-24T07:20:00Z" };
  const result = await candidate({ ...ghEnv, GITHUB_RUN_ID: "77", GITHUB_RUN_ATTEMPT: "1" },
    slotApi("2026-12-24T07:40:00Z", ci, [run], { 50: [slotReport(SHA, "Slot satisfied")] }));
  assert.deepEqual(result, { sha: SHA, tried: true });
});

test("slot summary is red for pre-cutover stops and failed verification, green with no image changes", () => {
  const outcome = (details) => slotResult(details).state;
  assert.equal(outcome({ plan: "unchanged" }), "satisfied");
  assert.equal(outcome({ plan: "current" }), "satisfied");
  assert.equal(outcome({ plan: "approval", deploy: "skipped" }), "approval");
  assert.equal(outcome({ build: "failure", deploy: "skipped" }), "retry");
  assert.equal(outcome({ deploy: "failure", state: "pull-failed" }), "retry");
  assert.equal(outcome({ deploy: "failure", state: "registry-failed" }), "retry");
  assert.equal(outcome({ planResult: "failure", deploy: "skipped" }), "retry");
  assert.equal(outcome({ plan: "blocked", planResult: "failure", deploy: "skipped" }), "blocked");
  assert.equal(outcome({ deploy: "failure", cutoverStep: "skipped" }), "retry");
  assert.equal(outcome({ deploy: "failure", cutoverStep: "failure", verify: "failure" }), "closed");
  assert.equal(outcome({ state: "deployed", verify: "failure" }), "closed");
  assert.equal(outcome({ state: "deployed", verify: "success", cutover: "true" }), "shipped");
});

test("the authorize command serves a slot once, asks for approval once, and rechecks a later job's candidate", async (t) => {
  let earlier = [];
  let report = "Slot satisfied";
  const ci = [{ id: 1, run_attempt: 1, run_number: 1, head_sha: SHA, updated_at: "2026-12-24T07:10:00Z" }];
  const pulls = { [`commits/${SHA}/pulls`]: [{ number: 8, merged_at: "x", base: { ref: "main" }, merge_commit_sha: SHA }], "pulls/8": { merged_by: { login: "agent" } } };
  const server = createServer(async (req, res) => {
    const url = `https://api.test${req.url}`;
    let r = await slotApi("2026-12-24T07:20:00Z", ci, earlier, { 50: [slotReport(SHA, report)] })(url);
    if (!r.ok) r = await api(pulls)(url);
    res.writeHead(r.ok ? 200 : 404).end(r.ok ? JSON.stringify(await r.json()) : "");
  }).listen(0, "127.0.0.1");
  t.after(() => server.close());
  await new Promise((r) => server.once("listening", r));
  const authorizes = (over) => new Promise((r) => execFile(process.execPath, [repoFile("scripts/cd-deploy.mjs"), "authorize"], { env: { PATH: process.env.PATH, GITHUB_API_URL: `http://127.0.0.1:${server.address().port}`, GH_TOKEN: "t", ...sched({ SLOT_SHA: "", ...over }) } }, (err, stdout, stderr) => r(err ? stderr : JSON.parse(stdout))));
  assert.match((await authorizes()).notice, /merged by agent/);
  assert.equal((await authorizes({ DEPLOY_OWNERS: "agent" })).deploy, "true");
  earlier = [{ id: 50, event: "schedule", conclusion: "failure", created_at: "2026-12-24T07:18:00Z" }];
  assert.deepEqual(await authorizes({ DEPLOY_OWNERS: "agent" }), { sha: SHA, deploy: "false", notice: "" });
  assert.equal((await authorizes({ GITHUB_RUN_ATTEMPT: "2", GITHUB_TRIGGERING_ACTOR: "ops" })).deploy, "true");
  assert.equal((await authorizes({ DEPLOY_OWNERS: "agent", CANDIDATE_SHA: SHA })).deploy, "true", "a later job of the same run is no second try");
  assert.match(await authorizes({ CANDIDATE_SHA: SHA }), /attempt 1 may not deploy/);
  report = undefined;
  assert.deepEqual(await authorizes(), { sha: SHA, deploy: "false", notice: "", stopped: "true" });
});

test("a slot without a successful build finds none, and a manual run reports it", async () => {
  const routes = { [`actions/artifacts?per_page=100&name=cd-qualification-${SHA}`]: { artifacts: [] } };
  assert.equal(await qualification(ghEnv, SHA, api(routes), true), undefined);
  routes[Object.keys(routes)[0]].artifacts.push({ expired: false, workflow_run: { id: 1 } });
  routes["actions/runs/1"] = { id: 1, conclusion: "failure" };
  assert.equal(await qualification(ghEnv, SHA, api(routes), true), undefined);
});

test("merger reads who merged the pull request whose merge commit is the candidate", async () => {
  const pulls = [
    { number: 7, merged_at: "x", base: { ref: "main" }, merge_commit_sha: "f".repeat(40) },
    { number: 8, merged_at: "x", base: { ref: "main" }, merge_commit_sha: SHA },
  ];
  assert.equal(await merger(ghEnv, SHA, api({ [`commits/${SHA}/pulls`]: pulls, "pulls/8": { merged_by: { login: "owner" } } })), "owner");
  assert.equal(await merger(ghEnv, SHA, api({ [`commits/${SHA}/pulls`]: [pulls[0]] })), "");
  await assert.rejects(merger(ghEnv, SHA, api({})), /HTTP 404/);
});

test("qualification finds the run behind an unexpired record for the candidate", async () => {
  const routes = {
    [`actions/artifacts?per_page=100&name=cd-qualification-${SHA}`]: { artifacts: [{ expired: true, workflow_run: { id: 1 } }, { expired: false, workflow_run: { id: 2 } }] },
    "actions/runs/2": { id: 2, path: ".github/workflows/cd-qualification.yml" },
  };
  assert.equal((await qualification(ghEnv, SHA, api(routes))).id, 2);
  await assert.rejects(qualification(ghEnv, SHA, api({ [`actions/artifacts?per_page=100&name=cd-qualification-${SHA}`]: { artifacts: [] } })), /no unexpired qualification record/);
});

test("qualification prefers the record of a successful retry over a cancelled run's", async () => {
  const routes = {
    [`actions/artifacts?per_page=100&name=cd-qualification-${SHA}`]: { artifacts: [{ expired: false, workflow_run: { id: 1 } }, { expired: false, workflow_run: { id: 2 } }] },
    "actions/runs/1": { id: 1, conclusion: "cancelled" },
    "actions/runs/2": { id: 2, conclusion: "success" },
  };
  assert.equal((await qualification(ghEnv, SHA, api(routes))).id, 2);
  // With no successful run, admit() still receives one to reject.
  routes["actions/runs/2"].conclusion = "failure";
  assert.equal((await qualification(ghEnv, SHA, api(routes))).id, 1);
});

test("a build made inside a slot counts by its build job, not by the rest of the run", async () => {
  const routes = (conclusion) => ({
    [`actions/artifacts?per_page=100&name=cd-qualification-${SHA}`]: { artifacts: [{ expired: false, workflow_run: { id: 42 } }] },
    "actions/runs/42": qrun({ path: ".github/workflows/cd-deploy.yml", event: "schedule", conclusion: "failure" }),
    "actions/runs/42/jobs?filter=all&per_page=100": { jobs: [{ name: "plan", conclusion: "success" }, { name: "build / build", conclusion }] },
  });
  assert.equal(admit(evidence(), await qualification(ghEnv, SHA, api(routes("success"))), want).version, VER);
  await assert.rejects(async () => admit(evidence(), await qualification(ghEnv, SHA, api(routes("failure"))), want), /did not succeed/);
});

// ---- admit: only the trusted X99 record for the candidate ----

const evidence = (over = {}) => ({
  schema: 1,
  repository: "acme/fork",
  source_sha: SHA,
  version: VER,
  run: { event: "push", id: "42", attempt: "1", runner: "x99-1" },
  images: {
    backend: { image: "ghcr.io/acme/fork-backend", digest: dg("1"), revision: SHA, version: VER, embedded_commit: SHA, embedded_version: VER },
    web: { image: "ghcr.io/acme/fork-web", digest: dg("2"), revision: SHA, version: VER },
  },
  cli: { name: "multica-linux-amd64", size: 9, sha256: "f".repeat(64), build_commit: SHA, commit: SHA.slice(0, 7), version: VER },
  ...over,
});
const qrun = (over = {}) => ({ id: 42, path: ".github/workflows/cd-qualification.yml", event: "push", head_branch: "main", conclusion: "success", repository: { full_name: "acme/fork" }, ...over });
const want = { sha: SHA, repository: "acme/fork" };

test("admit returns the two pinned refs of a trusted record", () => {
  assert.deepEqual(admit(evidence(), qrun(), want), { backend: `ghcr.io/acme/fork-backend@${dg("1")}`, web: `ghcr.io/acme/fork-web@${dg("2")}`, version: VER });
});

test("admit refuses tampered, mismatched and untrusted records", () => {
  const ev = evidence();
  ev.images.web.digest = "sha256:bad";
  assert.throws(() => admit(ev, qrun(), want), /web digest sha256:bad is not sha256/);
  assert.throws(() => admit(evidence(), qrun(), { ...want, sha: "d".repeat(40) }), /source_sha .* != d{40}/);
  assert.throws(() => admit(evidence(), qrun({ path: ".github/workflows/ci.yml" }), want), /not a cd-qualification.yml run/);
  assert.throws(() => admit(evidence(), qrun({ head_branch: "dev" }), want), /not a main push or manual run/);
  assert.throws(() => admit(evidence(), qrun({ event: "pull_request" }), want), /not a main push or manual run/);
  for (const event of ["push", "workflow_dispatch"]) assert.throws(() => admit(evidence(), qrun({ path: ".github/workflows/cd-deploy.yml", event }), want), /not a slot of main/);
  assert.throws(() => admit(evidence(), qrun({ event: "schedule" }), want), /not a main push or manual run/);
  assert.throws(() => admit(evidence(), qrun({ conclusion: "failure" }), want), /did not succeed/);
  assert.throws(() => admit(evidence(), qrun({ repository: { full_name: "evil/fork" } }), want), /from evil\/fork/);
  assert.throws(() => admit(evidence(), qrun({ id: 43 }), want), /record names run 42, not 43/);
});

// ---- cutover against a simulated E5 (fake podman, compose and health at the process and HTTP boundary) ----

const git = (dir, ...args) => execFileSync("git", ["-C", dir, ...args], { encoding: "utf8" }).trim();
function history(largeHistory = false, appliedSQL = "create table y (id int); ALTER TABLE y ADD CONSTRAINT y_fk FOREIGN KEY (id) REFERENCES y(id);") {
  const dir = mkdtempSync(join(tmpdir(), "cd-deploy-git-"));
  git(dir, "init", "-q", "-b", "main");
  git(dir, "config", "user.email", "t@t");
  git(dir, "config", "user.name", "t");
  mkdirSync(join(dir, "server/migrations"), { recursive: true });
  const commit = (file, msg) => (writeFileSync(join(dir, file), msg), git(dir, "add", "."), git(dir, "commit", "-qm", msg), git(dir, "rev-parse", "HEAD"));
  const base = commit("0.txt", "base");
  if (largeHistory) {
    writeFileSync(join(dir, "server/migrations/990000_padding.up.sql"), "-- padding\n".repeat(110000));
    git(dir, "add", ".");
    git(dir, "commit", "-qm", "large history");
  }
  const live = commit("server/migrations/990050_y.up.sql", appliedSQL);
  const plain = commit("b.txt", "plain");
  const migrating = commit("server/migrations/990100_x.up.sql", "migration");
  git(dir, "checkout", "-q", "-b", "side", base);
  const side = commit("c.txt", "side");
  git(dir, "checkout", "-q", "-b", "renumbered", live);
  git(dir, "mv", "server/migrations/990050_y.up.sql", "server/migrations/990200_y.up.sql");
  git(dir, "commit", "-qm", "renumber");
  const renamed = git(dir, "rev-parse", "HEAD");
  git(dir, "checkout", "-q", "main");
  git(dir, "checkout", "-q", "-b", "additive", plain);
  const additive = commit("server/migrations/990300_add.up.sql", "ALTER TABLE y ADD COLUMN label text; CREATE INDEX y_label ON y(label);");
  const destructive = commit("server/migrations/990400_drop.up.sql", "ALTER TABLE y DROP COLUMN id;");
  git(dir, "checkout", "-q", "-b", "fk-drop", plain);
  const fkDrop = commit("server/migrations/990500_fk.up.sql", "ALTER TABLE y DROP CONSTRAINT y_fk;");
  git(dir, "checkout", "-q", "-b", "reviewed", plain);
  const triggerSQL = "CREATE FUNCTION f() RETURNS trigger AS $$ BEGIN RETURN NEW; END; $$ LANGUAGE plpgsql; CREATE TRIGGER t BEFORE INSERT ON y FOR EACH ROW EXECUTE FUNCTION f();";
  const trigger = commit("server/migrations/990600_trigger.up.sql", triggerSQL);
  const misplaced = commit("server/migrations/990600_trigger.up.sql", "\n-- old-version-safe: misplaced reason\n" + triggerSQL);
  const marked = commit("server/migrations/990600_trigger.up.sql", "-- old-version-safe: old inserts retain their values\n" + triggerSQL);
  return { dir, base, live, plain, migrating, side, renamed, additive, destructive, fkDrop, trigger, marked, misplaced };
}

const ref = (kind, c) => `ghcr.io/acme/fork-${kind}@${dg(c)}`;

function e5({ appliedSQL, largeHistory = false, marker = "clear", backup = true, readySeconds = 0, observeSeconds = 20, broken = [], exited = [], unready = [], pullErrors = [], database = {} } = {}) {
  const h = history(largeHistory, appliedSQL);
  const state = mkdtempSync(join(tmpdir(), "cd-deploy-state-"));
  const config = join(state, "host.env");
  writeFileSync(config, ["COMPOSE=/opt/e5/compose", "PODMAN=/opt/e5/podman", "HEALTH_URL=https://e5.test/health", "READY_URL=https://e5.test/readyz", `STATE_DIR=${join(state, "cd")}`,
    "BACKEND_CONTAINER=be", "WEB_CONTAINER=fe", `READY_SECONDS=${readySeconds}`, `OBSERVE_SECONDS=${observeSeconds}`, ...(backup ? ["BACKUP=/opt/e5/backup"] : [])].join("\n"));
  // The commit each image reports on /health; images in `broken` never become healthy.
  const commitOf = { [dg("a")]: h.live, [dg("1")]: h.plain, [dg("3")]: h.migrating, [dg("5")]: h.side, [dg("6")]: h.renamed, [dg("7")]: h.additive, [dg("8")]: h.destructive, [dg("9")]: h.marked };
  const host = { running: { be: ref("backend", "a"), fe: ref("web", "a") }, calls: [], images: [], dead: new Set(), tracked: new Set(), onSleep: () => {} };
  const lastJob = { run: "100", attempt: "1", runner: "e5-1" };
  if (marker) {
    mkdirSync(join(state, "cd"), { recursive: true });
    writeFileSync(join(state, "cd/marker.json"), JSON.stringify({ state: marker, sha: h.live, backend: host.running.be, web: host.running.fe, job: lastJob }));
  }
  const run = (cmd, args, opts) => {
    if (cmd === "git") return spawnSync(cmd, ["-C", h.dir, ...args], opts);
    host.calls.push([cmd, ...args].join(" "));
    host.onCall?.(args);
    // A real child with the caller's options: what podman, conmon and rootlessport would inherit.
    host.tracked.add(spawnSync("sh", ["-c", 'printf %s "${RUNNER_TRACKING_ID-none}"'], { ...opts, encoding: "utf8" }).stdout);
    if (cmd === "/bin/sh" && args[1] === "command -v systemd-run") {
      if (database.lookupFails) throw new Error("lookup failed");
      return { status: 0, stdout: "/usr/bin/systemd-run\n" };
    }
    if (cmd === "/opt/e5/podman" && (args[0] === "run" || args[1] === "run") && args.some(arg => arg.startsWith("--health-cmd="))) {
      return { status: database.probeExit ?? 0, stderr: database.probeStderr };
    }
    if (args[0] === "port") return { status: 0, stdout: args[1] === "be" ? "8080/tcp -> 127.0.0.1:8080\n" : "3000/tcp -> 127.0.0.1:3000\n" };
    if (args[0] === "images") return { status: 0, stdout: JSON.stringify(host.images) };
    if (args[0] === "rmi") return { status: args[1] === "held" ? 2 : 0, stdout: "" };
    if (args[0] === "rm") {
      if (database.cleanupTimeout && args.at(-1).startsWith("cd-health-")) {
        return { status: null, error: new Error("spawnSync podman ETIMEDOUT") };
      }
      if (Object.hasOwn(host.running, args.at(-1))) host.running[args.at(-1)] = "";
      return { status: 0, stdout: "" };
    }
    if (args[0] === "ps") return { status: 0, stdout: "123456789abc\n" };
    if (args[0] === "inspect" && args[1] === "123456789abc") return { status: 0, stdout: "db-image-id\n" };
    if (args[0] === "inspect" && args.at(-1).includes("io.podman.compose.project")) return { status: 0, stdout: "test-project\n" };
    if (args[0] === "inspect" && args[1].startsWith("cd-health-")) {
      return { status: 0, stdout: database.scheduler === false ? "starting|0\n" : "healthy|1\n" };
    }
    if (args[0] === "healthcheck") {
      database.checks = (database.checks ?? 0) + 1;
      const unhealthy = database.checks <= (database.failChecks ?? 0);
      return { status: unhealthy ? 1 : 0, stdout: unhealthy ? "pg_isready: no response\n" : "" };
    }
    if (args[0] === "start" && args[1] !== "123456789abc") {
      if (database.scheduler === false && !database.checks) throw new Error("Postgres is still starting");
      const c = args[1];
      if (host.running[c] !== host.pending[c]) { host.running[c] = host.pending[c]; if (!host.stuck) host.dead.delete(c); }
    }
    if (cmd === "/opt/e5/podman" && args[0] === "inspect") {
      const r = host.running[args[1]];
      if (!r) return { status: 125, stdout: "", stderr: "no such container" };
      // An exited container keeps its image digest, as podman reports it.
      return { status: 0, stdout: `${r.replace(/@.*/, ":sha-tag")}|${r.split("@")[1]}|${exited.includes(r.split("@")[1]) ? "exited" : "running"}\n` };
    }
    if (args[0] === "pull" && args[1] === ref("web", "4") && pullErrors.length) {
      const failure = pullErrors.shift();
      if (failure instanceof Error) return { status: null, error: failure };
      return { status: 125, stdout: "", stderr: failure };
    }
    if (cmd === "/opt/e5/compose") {
      const y = readFileSync(args[1], "utf8");
      if (!args.includes("--no-start") && database.scheduler === false) {
        return { status: null, error: new Error("waiting for postgres: starting with empty health log") };
      }
      host.pending = { be: y.match(/backend:\n\s+image: (\S+)/)[1], fe: y.match(/frontend:\n\s+image: (\S+)/)[1] };
    }
    return { status: 0, stdout: "", stderr: "" };
  };
  const fetchImpl = async (url) => {
    if (host.dead.has(url.startsWith("http://127.0.0.1:3000/") ? "fe" : "be")) throw new TypeError("fetch failed");
    const response = host.onFetch?.(url);
    if (response) return response;
    if (url.startsWith("http://127.0.0.1:3000/")) return { ok: !(url.endsWith("/api/config") && host.dead.has("be")) };
    const d = host.running.be.split("@")[1];
    if (url.endsWith("/readyz")) return unready.includes(d) ? badReadiness() : { ok: true, json: async () => ({ status: "ok" }) };
    return broken.includes(d) ? { ok: false, status: 502 } : { ok: true, json: async () => ({ status: "ok", commit: commitOf[d] }) };
  };
  const logs = [];
  const summaries = [];
  const deps = { run, fetchImpl, summary: (line) => summaries.push(line), sleep: async (ms) => host.onSleep(ms), log: s => logs.push(s) };
  const served = [];
  const rollbacks = [];
  const go = (o, hooks) => cutover({ config, run: "200", attempt: "1", runner: "e5-1", ...o }, {
    ...deps,
    ...hooks,
    served: (sha, rolledBack) => {
      served.push(sha);
      if (rolledBack) rollbacks.push(sha);
    },
  });
  const read = () => JSON.parse(readFileSync(join(state, "cd/marker.json"), "utf8"));
  return { h, host, go, read, state, served, rollbacks, logs, summaries };
}

// Every host command that is not a read.
const mutations = (host) => host.calls.filter((c) => !/ (inspect|port|ps) /.test(c));

test("an eligible candidate reaches E5 by pinned digest only and becomes the new baseline", async () => {
  const { h, host, go, read } = e5();
  assert.equal(await go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), "deployed");
  assert.ok(host.calls.includes(`/opt/e5/podman pull ${ref("backend", "1")}`));
  assert.ok(host.calls.includes(`/opt/e5/podman pull ${ref("web", "1")}`));
  const up = host.calls.filter((c) => c.startsWith("/opt/e5/compose"));
  assert.equal(up.length, 1);
  assert.match(up[0], /-f \S+images\.yml up --no-start --no-build backend frontend$/);
  assert.ok(!host.calls.some((c) => /\bbuild\b/.test(c.replace("--no-build", ""))), "never builds on E5");
  assert.match(readFileSync(up[0].match(/-f (\S+images\.yml)/)[1], "utf8"), /frontend:\n {4}image: \S+\n {4}stop_grace_period: 2s\n$/, "a web container that will not stop cannot keep the backend down");
  const m = read();
  assert.deepEqual([m.state, m.sha, m.backend, m.web], ["clear", h.plain, ref("backend", "1"), ref("web", "1")]);
  assert.deepEqual(m.job, { run: "200", attempt: "1", runner: "e5-1" });
  assert.equal(m.previous.sha, h.live, "keeps the rollback marker to the predecessor");
});

test("cutover actively checks Postgres when the scheduler leaves it starting with an empty log", async () => {
  const database = { scheduler: false, failChecks: 1 };
  const { h, host, go, summaries } = e5({ database });
  assert.equal(await go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), "deployed");
  assert.equal(database.checks, 2);
  assert.match(summaries[0], /scheduler.*starting.*0/i);
  const calls = host.calls;
  const cleanup = calls.findIndex(c => c.includes("rm -f --time 0 --ignore cd-health-"));
  assert.ok(cleanup >= 0 && cleanup < calls.findIndex(c => c.includes("--no-start")));
  assert.ok(calls.findLastIndex(c => c.includes("healthcheck run")) < calls.indexOf("/opt/e5/podman start be"));
});

for (const probeExit of [0, 125]) {
  test(`cutover captures bounded diagnostics from a scheduler probe with exit ${probeExit}`, async (t) => {
    const token = "fixture-42b19a3";
    const env = process.env;
    process.env = { ...env, GH_TOKEN: token, DISABLE_HC_SYSTEMD: "true",
      XDG_RUNTIME_DIR: "/run/user/123", DBUS_SESSION_BUS_ADDRESS: "unix:path=/run/user/123/bus" };
    t.after(() => { process.env = env; });
    const database = {
      probeExit,
      lookupFails: probeExit !== 0,
      probeStderr: ["debug: unrelated detail", "debug: health timer checked",
        `warning: systemd reported ${token}`, ...Array(30).fill("debug: D-Bus timer"),
        "debug: final unrelated detail"].join("\n"),
    };
    const { h, host, go, logs, summaries } = e5({ database });
    assert.equal(await go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), "deployed");
    const output = [...logs, ...summaries].join("\n");
    assert.match(output, /health timer checked/);
    assert.doesNotMatch(output, /unrelated detail|fixture-42b19a3/);
    assert.equal(logs.filter(line => line.includes("D-Bus timer")).length, 18);
    assert.match(output, /DISABLE_HC_SYSTEMD="true"/);
    assert.match(output, /XDG_RUNTIME_DIR="\/run\/user\/123"/);
    assert.match(output, /DBUS_SESSION_BUS_ADDRESS="unix:path=\/run\/user\/123\/bus"/);
    assert.match(output, probeExit ? /systemd-run="unavailable"/ : /systemd-run="\/usr\/bin\/systemd-run"/);
    assert.match(summaries.join("\n"), probeExit ? /preflight did not pass/ : /automatic check passed/);
    assert.deepEqual(host.calls.filter(line => line.includes("--log-level=debug")).map(line => line.split(" ").slice(0, 3)), [
      ["/opt/e5/podman", "--log-level=debug", "run"],
    ]);
  });
}

test("the scheduler probe waits for a check and warns if cleanup times out", async () => {
  const database = { scheduler: false, cleanupTimeout: true };
  const { h, host, go, logs, summaries } = e5({ database, observeSeconds: 0 });
  const waits = [];
  host.onSleep = (ms) => {
    waits.push(ms);
    database.scheduler = true;
  };
  assert.equal(await go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), "deployed");
  assert.deepEqual(waits, [2000]);
  assert.ok(summaries.some(line => line.includes("automatic check passed")));
  for (const output of [logs, summaries]) {
    assert.ok(output.some(line => /WARNING:.*probe cleanup failed.*ETIMEDOUT/.test(line)));
  }
});

test("failed database checks are bounded and rollback checks its database too", async () => {
  const database = { scheduler: false, failChecks: 20 };
  const { h, host, go, read } = e5({ database });
  await assert.rejects(go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }),
    /Postgres.*pg_isready: no response.*rolled back/);
  assert.equal(database.checks, 21);
  assert.equal(host.calls.filter(c => c.includes("start 123456789abc")).length, 2);
  assert.equal(read().sha, h.live);
});

test("one bad final observation sample deploys after the next sample passes", async () => {
  const e = e5();
  let samples = 0;
  e.host.onSleep = () => { samples++; };
  e.host.onFetch = (url) => {
    if (samples === 2 && url.endsWith("/api/config")) throw new DOMException("timed out", "TimeoutError");
  };
  assert.equal(await e.go(release(e, e.h.plain)), "deployed");
  assert.equal(samples, 3);
  assert.match(e.logs.join("\n"), /observation.*\/api\/config: client timeout \(10 s\)/);
  assert.equal(e.read().sha, e.h.plain);
});

const badReadiness = () => ({
  ok: false,
  status: 503,
  json: async () => ({ status: "not_ready", checks: { db: "error", migrations: "ok" } }),
});

test("three consecutive bad observation samples name the probe and restore the predecessor", async () => {
  const e = e5({ observeSeconds: 40 });
  let samples = 0;
  e.host.onSleep = () => { if (e.host.running.be === ref("backend", "1")) samples++; };
  e.host.onFetch = (url) => {
    if (e.host.running.be === ref("backend", "1") && url.endsWith("/readyz") && [1, 2, 4, 5, 6].includes(samples)) return badReadiness();
  };
  let retryable = false;
  await assert.rejects(e.go(release(e, e.h.plain), { pullFailed: () => { retryable = true; } }),
    /observation.*\/readyz: HTTP 503.*3 consecutive bad samples.*rolled back to/);
  assert.equal(retryable, false);
  const failed = e.logs.filter((line) => line.includes("observation window sample failed"));
  assert.equal(samples, 6, "the healthy third sample resets the first streak");
  assert.equal(failed.length, 5);
  for (const line of failed) assert.match(line, /\/readyz: HTTP 503, checks=\{"db":"error","migrations":"ok"\}/);
  assert.deepEqual([e.read().state, e.read().sha, e.read().rolledBackFrom], ["suspended", e.h.live, e.h.plain]);
});

test("observation rolls back on the first changed digest or commit even when readiness fails", async () => {
  for (const changed of ["web", "commit"]) {
    const e = e5();
    let samples = 0;
    e.host.onSleep = () => {
      if (e.host.running.be !== ref("backend", "1")) return;
      samples++;
      if (changed === "web") e.host.running.fe = ref("web", "9");
    };
    e.host.onFetch = (url) => {
      if (!samples || e.host.running.be !== ref("backend", "1")) return;
      if (url.endsWith("/readyz")) return badReadiness();
      if (changed === "commit" && url.endsWith("/health")) {
        return { ok: true, status: 200, json: async () => ({ status: "ok", commit: e.h.live }) };
      }
    };
    await assert.rejects(e.go(release(e, e.h.plain)), new RegExp(`observation.*${changed} changed.*rolled back to`));
    assert.equal(samples, 1);
    assert.equal(e.read().sha, e.h.live);
  }
});

test("readback logs a bad readiness sample while waiting for startup", async () => {
  const e = e5({ readySeconds: 5 });
  let failures = 0;
  e.host.onFetch = (url) => {
    if (e.host.running.be === ref("backend", "1") && url.endsWith("/readyz") && failures++ === 0) return badReadiness();
  };
  assert.equal(await e.go(release(e, e.h.plain)), "deployed");
  assert.equal(e.logs.filter((line) => line.startsWith("E5 readback failed")).length, 1);
  assert.match(e.logs.join("\n"), /readback failed: \/readyz: HTTP 503, checks=\{"db":"error","migrations":"ok"\}/);
});

test("a deployment removes older images of the two packages and keeps the live and previous release", async () => {
  const { h, host, go } = e5();
  const image = (Id, ...RepoDigests) => ({ Id, RepoDigests });
  host.images = [image("live", ref("backend", "1")), image("previous", ref("web", "a")), image("old", ref("backend", "7")), image("held", ref("web", "8")), image("other", `docker.io/library/postgres@${dg("9")}`), image("local")];
  assert.equal(await go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), "deployed", "a refused removal does not fail the deployment");
  assert.deepEqual(host.calls.filter((c) => c.includes(" rmi ")), ["/opt/e5/podman rmi old", "/opt/e5/podman rmi held"]);
  const failed = e5({ broken: [dg("1")] });
  failed.host.images = host.images;
  await assert.rejects(failed.go({ sha: failed.h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /rolled back to/);
  assert.ok(!failed.host.calls.some((c) => c.includes(" rmi ")));
});

test("a hold proxy rejects health or readiness through ingress before any mutation", async () => {
  for (const key of ["HEALTH_URL", "READY_URL"]) {
    for (const base of ["https://e5.test", "http://127.0.0.1:13100", "http://127.0.0.1:18180"]) {
      const e = e5();
      const config = join(e.state, "host.env");
      const direct = readFileSync(config, "utf8").replaceAll("https://e5.test", "http://127.0.0.1:8080");
      const path = key === "HEALTH_URL" ? "/health" : "/readyz";
      writeFileSync(config, direct.replace(key + "=http://127.0.0.1:8080" + path, key + "=" + base + path) + "\nPROXY_STATE_DIR=" + join(e.state, "proxy"));
      const before = e.read();
      await assert.rejects(e.go({ sha: e.h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /must bypass the hold proxy/);
      assert.deepEqual(mutations(e.host), []);
      assert.deepEqual(e.read(), before);
      assert.ok(!existsSync(join(e.state, "proxy/upstream")));
    }
  }
});

test("with a hold proxy, requests wait from just before the swap until the new release answers, and never longer", async () => {
  const proxied = (o) => {
    const e = e5(o);
    const proxy = join(e.state, "proxy");
    const config = join(e.state, "host.env");
    writeFileSync(config, readFileSync(config, "utf8").replaceAll("https://e5.test", "http://127.0.0.1:8080") + `\nPROXY_STATE_DIR=${proxy}\n`);
    const upstream = () => (existsSync(join(proxy, "upstream")) ? readFileSync(join(proxy, "upstream"), "utf8").trim() : "");
    const seen = [];
    e.host.onCall = (args) => seen.push([args.includes("up") ? "up" : args[0], upstream()]);
    e.host.onSleep = () => seen.push(["observe", upstream()]);
    return { ...e, seen, upstream, o: { sha: e.h.plain, backend: ref("backend", "1"), web: ref("web", "1") } };
  };
  const good = proxied();
  assert.equal(await good.go(good.o), "deployed");
  const at = good.seen.findIndex(([what]) => what === "up");
  assert.ok(good.seen.slice(0, at).every(([, to]) => to !== "127.0.0.2"), "pulling images holds nobody");
  const observed = good.seen.findIndex(([what]) => what === "observe");
  assert.ok(good.seen.slice(at, observed).every(([, to]) => to === "127.0.0.2"), "held until the readback is done");
  assert.deepEqual(good.seen[observed], ["observe", "127.0.0.1"]);

  const bad = proxied({ broken: [dg("1")] });
  await assert.rejects(bad.go(bad.o), /rolled back to/);
  assert.deepEqual(bad.seen.filter(([what]) => what === "up").map(([, to]) => to), ["127.0.0.2", "127.0.0.2"], "the rollback is a swap too");
  assert.equal(bad.upstream(), "127.0.0.1");

  // The deploy job died while it held requests: the verify job lets them go before anything else.
  writeFileSync(join(good.state, "proxy/upstream"), "127.0.0.2\n");
  good.seen.length = 0;
  assert.equal(await good.go({ sha: good.h.plain, verify: true }), "verified");
  assert.ok(good.seen.every(([, to]) => to === "127.0.0.1"));
});

test("a failed cutover restores the predecessor by digest and suspends deployments", async () => {
  const { h, host, go, read } = e5({ broken: [dg("1")] });
  await assert.rejects(go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /rolled back to/);
  assert.equal(host.calls.filter((c) => c.startsWith("/opt/e5/compose")).length, 2);
  assert.ok(host.calls.includes(`/opt/e5/podman pull ${ref("backend", "a")}`));
  assert.deepEqual(host.running, { be: ref("backend", "a"), fe: ref("web", "a") });
  const m = read();
  assert.deepEqual([m.state, m.sha, m.backend], ["suspended", h.live, ref("backend", "a")]);
  await assert.rejects(go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /deployments are suspended/);
});

test("a candidate with new migrations takes a backup first and never rolls back onto the newer schema", async () => {
  const { h, host, go, read } = e5({ broken: [dg("3")] });
  await assert.rejects(go({ sha: h.migrating, backend: ref("backend", "3"), web: ref("web", "3") }), /rollback blocked: .* adds migrations server\/migrations\/990100_x\.up\.sql/);
  assert.ok(host.calls.indexOf("/opt/e5/backup") >= 0 && host.calls.indexOf("/opt/e5/backup") < host.calls.findIndex((c) => c.startsWith("/opt/e5/compose")));
  assert.equal(host.calls.filter((c) => c.startsWith("/opt/e5/compose")).length, 1);
  assert.equal(read().state, "suspended");
});

test("new migrations without a host backup command are refused before any pull", async () => {
  const { h, host, go, read } = e5({ backup: false });
  await assert.rejects(go({ sha: h.migrating, backend: ref("backend", "3"), web: ref("web", "3") }), /BACKUP/);
  assert.deepEqual(mutations(host), []);
  assert.equal(read().state, "clear");
});

test("cutover retries only the missing blob before arming E5", async () => {
  const { h, host, go, read } = e5({ pullErrors: ["reading blob sha256:abc: fetching blob: blob unknown"] });
  const pauses = [];
  host.onSleep = (ms) => {
    if (read().state === "clear" && read().sha === h.live) pauses.push(ms);
  };
  const backend = ref("backend", "3"), web = ref("web", "4");
  assert.equal(await go({ sha: h.migrating, backend, web }), "deployed");
  assert.deepEqual(pauses, [5000]);
  assert.deepEqual(mutations(host).slice(0, 3), [backend, web, web].map(image => `/opt/e5/podman pull ${image}`));
});

test("the local 900 s pull timeout stops cutover immediately", async () => {
  const timeout = Object.assign(new Error("spawnSync /opt/e5/podman ETIMEDOUT"), { code: "ETIMEDOUT" });
  const { h, host, go, read } = e5({ pullErrors: [timeout] });
  const before = read();
  host.onSleep = () => assert.fail("local timeout must not retry");
  const backend = ref("backend", "3"), web = ref("web", "4");
  await assert.rejects(go({ sha: h.migrating, backend, web }), /pull failed: spawnSync .* ETIMEDOUT/);
  assert.deepEqual(mutations(host), [backend, web].map(image => `/opt/e5/podman pull ${image}`));
  assert.deepEqual(read(), before);
});

test("network retries stop after three pulls and leave the live deployment clear", async () => {
  const { h, host, go, read } = e5({ pullErrors: ["connection reset by peer", "ETIMEDOUT", "unexpected EOF"] });
  const pauses = [];
  host.onSleep = (ms) => pauses.push(ms);
  const before = read();
  await assert.rejects(go({ sha: h.migrating, backend: ref("backend", "3"), web: ref("web", "4") }), /pull failed: unexpected EOF/);
  assert.deepEqual(pauses, [5000, 10000]);
  assert.deepEqual(read(), before);
  assert.ok(mutations(host).every(c => c.includes(" pull ")));
});

test("an image that cannot be pulled leaves E5 and the baseline alone, so the next run can deploy", async () => {
  const { h, host, go, read } = e5({ pullErrors: ["unauthorized"] });
  host.onSleep = () => assert.fail("authorization failure must not retry the podman command");
  const target = { sha: h.migrating, backend: ref("backend", "3"), web: ref("web", "4") };
  let retryable = false;
  await assert.rejects(go(target, { pullFailed: () => { retryable = true; } }), /pull failed: unauthorized/);
  assert.equal(retryable, true);
  assert.ok(!host.calls.some((c) => c.startsWith("/opt/e5/compose") || c === "/opt/e5/backup"));
  assert.deepEqual([read().state, read().sha], ["clear", h.live]);
  host.onSleep = () => {};
  assert.equal(await go({ ...target, run: "201" }), "deployed");
  assert.equal(read().sha, h.migrating);
});

test("a manual Compose deployment is detected, refused and suspends deployments", async () => {
  const { h, host, go, read } = e5();
  host.running.be = ref("backend", "9");
  await assert.rejects(go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /E5 differs from the last runner deployment: .*backend/);
  assert.equal(read().state, "suspended");
  assert.ok(!host.calls.some((c) => c.includes(" pull ") || c.startsWith("/opt/e5/compose")));
});

test("the dry run plans the cutover and changes nothing", async () => {
  const { h, host, go, read } = e5();
  assert.equal(await go({ sha: h.migrating, backend: ref("backend", "3"), web: ref("web", "3"), dryRun: true }), "planned");
  assert.deepEqual(mutations(host), []);
  assert.equal(read().state, "clear");
  const drifted = e5();
  drifted.host.running.fe = ref("web", "9");
  await assert.rejects(drifted.go({ sha: drifted.h.plain, backend: ref("backend", "1"), web: ref("web", "1"), dryRun: true }), /E5 differs/);
  assert.equal(drifted.read().state, "clear", "a dry run never writes the marker");
});

test("the plan decides before any build whether a slot has work, and changes nothing", async () => {
  const { h, host, go, read } = e5();
  const before = read();
  assert.equal(await go({ sha: h.migrating, dryRun: true, plan: true }), "planned");
  assert.equal(await go({ sha: h.live, dryRun: true, plan: true }), "current");
  assert.equal(await go({ sha: h.base, dryRun: true, plan: true }), "current", "E5 already runs a newer commit");
  assert.equal(await go({ sha: h.plain, dryRun: true, plan: true }), "unchanged", "b.txt is in no image");
  await assert.rejects(go({ sha: h.side, dryRun: true, plan: true }), /stale candidate/);
  assert.deepEqual([mutations(host), read()], [[], before]);
  const suspended = e5({ marker: "suspended" });
  await assert.rejects(suspended.go({ sha: suspended.h.migrating, dryRun: true, plan: true }), /deployments are suspended/);
});

test("every repository file the Dockerfiles copy counts as an image change; tests do not", () => {
  const copied = ["Dockerfile", "Dockerfile.web"].flatMap((f) => [f, ...readFileSync(repoFile(f), "utf8").split("\n").filter((l) => /^(COPY|ADD) /.test(l) && !l.includes("--from=")).flatMap((l) => l.split(/\s+/).slice(1, -1).filter((w) => !w.startsWith("--")))]);
  assert.ok(copied.length > 15);
  const inputs = IMAGE_INPUTS.filter((p) => !p.startsWith(":"));
  for (const path of copied.map((p) => p.replace(/\/$/, ""))) assert.ok(inputs.some((i) => path === i || path.startsWith(`${i}/`)), `${path} is copied into an image but is not an image input`);
  const listed = (path) => execFileSync("git", ["-C", repoFile("."), "ls-files", "--", ...IMAGE_INPUTS], { encoding: "utf8", maxBuffer: 1 << 26 }).split("\n").includes(path);
  assert.ok(listed("server/go.mod") && listed("apps/web/next.config.ts"));
  assert.ok(!listed("scripts/cd-deploy.mjs") && !listed("server/cmd/server/main_test.go"));
});

test("stale candidates and unfinished or missing baselines are refused", async () => {
  const stale = e5();
  await assert.rejects(stale.go({ sha: stale.h.side, backend: ref("backend", "5"), web: ref("web", "5") }), /stale candidate/);
  const armed = e5({ marker: "armed" });
  await assert.rejects(armed.go({ sha: armed.h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /deployments are armed/);
  const none = e5({ marker: null });
  await assert.rejects(none.go({ sha: none.h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /no runner baseline/);
  const same = e5();
  assert.equal(await same.go({ sha: same.h.live, backend: ref("backend", "a"), web: ref("web", "a") }), "current");
});

test("adopting the already-serving candidate returns current without changing containers", async () => {
  const { h, go, host, read } = e5({ marker: "suspended" });
  assert.equal(await go({ sha: h.live, backend: ref("backend", "a"), web: ref("web", "a"), adopt: true }), "current");
  assert.equal(read().adopted, true);
  assert.deepEqual(mutations(host), []);
});

test("adopt sets a missing baseline and a later run can deploy", async () => {
  const { h, go, host, read } = e5({ marker: null });
  assert.equal(await go({ sha: h.live, backend: ref("backend", "a"), web: ref("web", "a"), adopt: true }), "current");
  assert.deepEqual([read().state, read().sha, read().backend, read().web], ["clear", h.live, ref("backend", "a"), ref("web", "a")]);
  assert.deepEqual(mutations(host), []);
  assert.equal(await go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1"), run: "201" }), "deployed");
  assert.equal(read().previous.sha, h.live);
});

test("adopt refuses a wrong commit or either wrong digest without writing the suspended marker", async () => {
  const { h, go, host, state } = e5({ marker: "suspended" });
  const marker = join(state, "cd/marker.json");
  const before = readFileSync(marker);
  const requested = { sha: h.live, backend: ref("backend", "a"), web: ref("web", "a"), adopt: true };
  for (const [override, reason] of [
    [{ sha: h.plain }, /cannot adopt: commit changed/],
    [{ backend: ref("backend", "1") }, /cannot adopt: backend changed/],
    [{ web: ref("web", "1") }, /cannot adopt: web changed/],
  ]) {
    await assert.rejects(go({ ...requested, ...override }), reason);
    assert.deepEqual(readFileSync(marker), before);
    assert.deepEqual(mutations(host), []);
  }
});

test("verify after an adopt-only run reports failed readback without changing containers", async () => {
  const { h, go, host, read, served } = e5({ marker: "suspended" });
  const deployState = await go({ sha: h.live, backend: ref("backend", "a"), web: ref("web", "a"), adopt: true });
  assert.equal(deployState, "current");
  assert.equal(await go({ sha: h.live, verify: true, deployState }), "verified");
  const before = read();
  host.dead.add("fe");
  for (const state of [deployState, ""]) {
    await assert.rejects(go({ sha: h.live, verify: true, deployState: state }), /baseline.*\/login: request failed.*not recreated/s);
    assert.deepEqual(mutations(host), []);
    assert.deepEqual(read(), before);
    assert.deepEqual(served, [h.live], "only the healthy readback reports the baseline");
  }
});

// ---- what happens to the containers when the deploy job ends ----

test("nothing the cutover or its rollback starts carries the runner's tracking id", async (t) => {
  // actions/runner kills every process with the job's RUNNER_TRACKING_ID in its environment when the job ends.
  const before = process.env.RUNNER_TRACKING_ID;
  process.env.RUNNER_TRACKING_ID = "github_job";
  t.after(() => (before === undefined ? delete process.env.RUNNER_TRACKING_ID : (process.env.RUNNER_TRACKING_ID = before)));
  const good = e5();
  await good.go({ sha: good.h.plain, backend: ref("backend", "1"), web: ref("web", "1") });
  assert.deepEqual([...good.host.tracked], ["none"]);
  const bad = e5({ broken: [dg("1")] });
  await assert.rejects(bad.go({ sha: bad.h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /rolled back to/);
  assert.deepEqual([...bad.host.tracked], ["none"]);
});

test("a web container that is Up but whose port does not answer is not healthy", async () => {
  const { h, host, go, read } = e5();
  host.dead.add("fe");
  await assert.rejects(go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /E5 differs from the last runner deployment: \/login: request failed/);
  assert.equal(read().state, "suspended");
  const late = e5();
  late.host.onSleep = () => { late.host.onSleep = () => {}; late.host.dead.add("fe"); };
  await assert.rejects(late.go({ sha: late.h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /observation window.*rolled back to/s);
});

test("verify passes only when the containers still serve the candidate, and changes nothing", async () => {
  const { h, host, go, read } = e5();
  const o = { sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") };
  await go(o);
  const [before, calls] = [read(), mutations(host).length];
  assert.equal(await go({ sha: h.plain, verify: true }), "verified");
  assert.deepEqual([read(), mutations(host).length], [before, calls]);
});

test("verify recreates containers that died with the deploy job once, from the pinned digests, and still fails", async () => {
  for (const [dead, removed] of [[["be", "fe"], ["fe", "be"]], [["fe"], ["fe"]]]) {
    const { h, host, go, read } = e5();
    const deployState = await go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") });
    assert.equal(deployState, "deployed");
    dead.forEach((c) => host.dead.add(c));
    host.calls.length = 0;
    await assert.rejects(go({ sha: h.plain, verify: true, deployState }), /does not serve its baseline.*recreated once.*serves again/s);
    assert.deepEqual(mutations(host).map((c) => c.replace(/-f \S+images\.yml /, "")), [
      ...removed.map((c) => `/opt/e5/podman rm -f --ignore ${c}`),
      "/opt/e5/compose up --no-start --no-build backend frontend",
      "/opt/e5/podman start 123456789abc", "/opt/e5/podman healthcheck run 123456789abc",
      "/opt/e5/podman start be", "/opt/e5/podman start fe",
    ]);
    assert.deepEqual(host.running, { be: ref("backend", "1"), fe: ref("web", "1") });
    assert.equal(await go({ sha: h.plain, verify: true, deployState }), "verified", "the marker stays usable");
    assert.equal(read().state, "clear");
  }
  const stuck = e5();
  const deployState = await stuck.go({ sha: stuck.h.plain, backend: ref("backend", "1"), web: ref("web", "1") });
  stuck.host.stuck = true;
  stuck.host.dead.add("be");
  stuck.host.calls.length = 0;
  await assert.rejects(stuck.go({ sha: stuck.h.plain, verify: true, deployState }), /recreated once.*still not serving/s);
  assert.equal(stuck.host.calls.filter((c) => c.startsWith("/opt/e5/compose")).length, 1);
});

test("verify never touches containers after a failed cutover, another deployment or a digest change", async () => {
  const refuses = async (e, sha, message) => {
    e.host.dead.add("be");
    e.host.calls.length = 0;
    await assert.rejects(e.go({ sha, verify: true }), message);
    assert.deepEqual(mutations(e.host), []);
  };
  const migrated = e5({ broken: [dg("3")] });
  await assert.rejects(migrated.go({ sha: migrated.h.migrating, backend: ref("backend", "3"), web: ref("web", "3") }), /rollback blocked/);
  await refuses(migrated, migrated.h.migrating, /does not serve.*deployments are suspended.*rollback blocked/s);
  const rolledBack = e5({ broken: [dg("1")] });
  await assert.rejects(rolledBack.go({ sha: rolledBack.h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /rolled back/);
  await refuses(rolledBack, rolledBack.h.plain, /does not serve.*deployments are suspended.*not recreated/s);
  const other = e5();
  await refuses(other, other.h.plain, /baseline is .* not the candidate/);
  const changed = e5();
  changed.host.running.fe = ref("web", "9");
  await refuses(changed, changed.h.live, /web .*not the pinned/);
  const unfinished = e5({ marker: "armed" });
  await refuses(unfinished, unfinished.h.live, /deployments are armed/);
  const none = e5({ marker: null });
  await refuses(none, none.h.live, /no runner baseline/);
});

// ---- what may be recorded as live ----

const release = (e, c) => ({ sha: c, backend: ref("backend", "1"), web: ref("web", "1") });

test("verify reports the candidate as served only when it passes", async () => {
  const ok = e5();
  await ok.go(release(ok, ok.h.plain));
  assert.deepEqual(ok.served, [], "the deploy job itself reports nothing");
  await ok.go({ sha: ok.h.plain, verify: true });
  assert.deepEqual(ok.served, [ok.h.plain]);
  const dead = e5();
  const deployState = await dead.go(release(dead, dead.h.plain));
  dead.host.dead.add("fe");
  await assert.rejects(dead.go({ sha: dead.h.plain, verify: true, deployState }), /recreated once/);
  const unfinished = e5({ marker: "armed" });
  await assert.rejects(unfinished.go({ sha: unfinished.h.live, verify: true }), /deployments are armed/);
  const untouched = e5();
  await assert.rejects(untouched.go({ sha: untouched.h.plain, verify: true }), /not the candidate/);
  assert.deepEqual([...dead.served, ...unfinished.served, ...untouched.served], []);
});

test("after a successful rollback verify reports the commit now served, and nothing when the rollback failed", async () => {
  const back = e5({ broken: [dg("1")] });
  await assert.rejects(back.go(release(back, back.h.plain)), /rolled back to/);
  await assert.rejects(back.go({ sha: back.h.plain, verify: true }), /suspended/);
  assert.deepEqual(back.served, [back.h.live]);
  assert.deepEqual(back.rollbacks, [back.h.live]);
  await assert.rejects(back.go({ sha: back.h.plain, verify: true, run: "300" }), /suspended/);
  assert.deepEqual(back.rollbacks, [back.h.live], "a later run did not perform the old rollback");
  const lost = e5({ broken: [dg("1")] });
  lost.host.onCall = (args) => { if (args[0] === "pull" && args[1].endsWith(dg("a"))) lost.host.dead.add("fe"); };
  lost.host.stuck = true;
  await assert.rejects(lost.go(release(lost, lost.h.plain)), /rollback to .* failed/);
  await assert.rejects(lost.go({ sha: lost.h.plain, verify: true }));
  const blocked = e5({ broken: [dg("3")] });
  await assert.rejects(blocked.go({ sha: blocked.h.migrating, backend: ref("backend", "3"), web: ref("web", "3") }), /rollback blocked/);
  await assert.rejects(blocked.go({ sha: blocked.h.migrating, verify: true }));
  assert.deepEqual([...lost.served, ...blocked.served], []);
});

// ---- workflow wiring ----

const workflowPath = repoFile(".github/workflows/cd-deploy.yml");
const workflowSkip = existsSync(workflowPath) ? false : "workflow file not present";
const workflow = () => readFileSync(workflowPath, "utf8");

test("the workflow is off until configured and deploys only on the listed E5 runner", { skip: workflowSkip }, () => {
  const wf = workflow();
  assert.match(wf, /vars\.CD_DEPLOY_REPOSITORY != '' && vars\.CD_DEPLOY_REPOSITORY == github\.repository/);
  assert.match(wf, /runs-on: \[self-hosted, linux, x64, "\$\{\{ vars\.CD_DEPLOY_RUNNER_LABEL \}\}"\]/);
  assert.match(wf, /environment:\n +name: e5-production/);
  assert.match(wf, /cancel-in-progress: false/);
  assert.doesNotMatch(wf, /compose|buildx|docker|podman (build|pull|run)/, "the workflow never builds or runs Compose itself");
  assert.equal((wf.match(/node scripts\/cd-deploy\.mjs authorize/g) ?? []).length, 4, "all runner jobs recheck the trigger on every attempt");
});

test("the deploy job's name records the commit it deploys, for the changelog", { skip: workflowSkip }, () => {
  assert.match(job("deploy"), /^ {4}name: deploy \$\{\{ needs\.authorize\.outputs\.sha \}\}$/m);
});

test("a second job verifies E5 after the deploy job ended, even when that job failed", { skip: workflowSkip }, () => {
  const [deploy, verify] = workflow().split("\n  deploy:\n")[1].split("\n  verify:\n");
  assert.ok(verify, "verify job");
  assert.match(verify, /^ {4}needs: \[authorize, deploy\]$/m);
  assert.match(verify, /^ {4}if: \$\{\{ always\(\) && needs\.authorize\.outputs\.deploy == 'true' && needs\.deploy\.result != 'skipped' && !inputs\.dry_run && .*state != 'pull-failed'.*state != 'registry-failed'.* \}\}$/m);
  const runner = /^ {4}runs-on: \[self-hosted.*$/m;
  assert.equal(verify.match(runner)[0], deploy.match(runner)[0]);
  assert.match(verify, /DEPLOY_STATE: \$\{\{ needs\.deploy\.outputs\.state \}\}/);
  assert.match(verify, /node scripts\/cd-deploy\.mjs authorize[\s\S]*cd-qualify\.mjs host[\s\S]*node scripts\/cd-deploy\.mjs verify/);
});

const job = (name) => workflow().split(`\n  ${name}:\n`)[1]?.split(/\n {2}(?=[\w-]+:\n)/)[0] ?? "";

test("the workflow passes the workflow commit and adopt to each authorization step", { skip: workflowSkip }, () => {
  assert.match(workflow(), /^ {6}workflow_sha:\n {8}description: .+\n {8}required: false\n {8}type: string$/m);
  for (const name of ["authorize", "plan", "deploy", "verify"]) {
    const step = job(name).split(/^ {6}- /m).find((step) => step.includes("run: node scripts/cd-deploy.mjs authorize"));
    assert.ok(step, `${name} authorization step`);
    assert.match(step, /^ {10}WORKFLOW_SHA: \$\{\{ inputs\.workflow_sha \}\}$/m, name);
    assert.match(step, /^ {10}ADOPT: \$\{\{ inputs\.adopt \}\}$/m, name);
  }
});

test("slots are off without the schedule variable, and planned before one build", { skip: workflowSkip }, () => {
  const wf = workflow();
  assert.match(wf, /^ {2}workflow_run:\n {4}workflows: \[CI\]\n {4}types: \[completed\]$/m);
  assert.doesNotMatch(wf, /github\.event\.workflow_run/, "a tick may come from any pull request, so nothing from its event is used");
  assert.match(job("authorize"), /^ {4}if: .*&& \(github\.event_name == 'workflow_dispatch' \|\| vars\.CD_SCHEDULE == 'on'\)/m);
  assert.match(job("plan"), /^ {4}if: .*deploy == 'true' && github\.event_name != 'workflow_dispatch' \}\}$/m);
  assert.match(job("plan"), /cd-deploy\.mjs authorize[\s\S]*cd-qualify\.mjs host[\s\S]*cd-deploy\.mjs plan/);
  assert.match(job("build"), /^ {4}needs: \[authorize, plan\]$/m);
  assert.match(job("build"), /^ {4}if: \$\{\{ needs\.plan\.outputs\.state == 'planned' && needs\.authorize\.outputs\.run == '' \}\}$/m);
  assert.match(job("build"), /uses: \.\/\.github\/workflows\/cd-qualification\.yml/);
});

// Evaluates a job's `if`; GitHub's operators match JavaScript's here.
const admits = (name, ctx) => new Function("needs", "github", "vars", "contains", "cancelled", `return ${job(name).match(/^ {4}if: \$\{\{ (.*) \}\}$/m)[1]}`)(ctx.needs, { event_name: ctx.event, ...ctx.github }, ctx.vars, (s, x) => s.includes(x), () => false);

test("automatic deploys explain a closed gate on main only", { skip: workflowSkip }, () => {
  assert.ok(job("explain-gate"), "a closed automatic gate needs an explanation job");
  const repository = "acme/fork";
  const run = (event, schedule, trusted, ref = "refs/heads/main") => {
    const ctx = { event, github: { repository, ref }, vars: { CD_SCHEDULE: schedule, CD_DEPLOY_REPOSITORY: trusted } };
    return [admits("authorize", ctx), admits("explain-gate", ctx)];
  };
  for (const event of ["schedule", "workflow_run"]) {
    assert.deepEqual(run(event, "off", repository), [false, true]);
    assert.deepEqual(run(event, "", repository), [false, true]);
    assert.deepEqual(run(event, "on", ""), [false, true]);
    assert.deepEqual(run(event, "on", "acme/other"), [false, true]);
    assert.deepEqual(run(event, "on", repository), [true, false]);
    assert.deepEqual(run(event, "off", repository, "refs/heads/dev"), [false, false]);
  }
  assert.deepEqual(run("workflow_dispatch", "off", repository), [true, false]);
  assert.deepEqual(run("workflow_dispatch", "off", ""), [false, false]);
});

test("the closed-gate job reports both settings and succeeds without credentials", { skip: workflowSkip }, (t) => {
  const explanation = job("explain-gate");
  assert.match(explanation, /^ {4}runs-on: ubuntu-24\.04$/m);
  assert.match(explanation, /^ {4}permissions: \{\}$/m);
  assert.doesNotMatch(explanation, /uses:|secrets\.|^ {4}needs:/m);
  assert.match(explanation, /REPOSITORY_MATCHES: \$\{\{ vars\.CD_DEPLOY_REPOSITORY == github\.repository \}\}/);
  const script = explanation.split("        run: |\n")[1].trimEnd().replace(/^ {10}/gm, "");
  const dir = mkdtempSync(join(tmpdir(), "cd-explain-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const summary = join(dir, "summary");
  for (const [SCHEDULE, REPOSITORY_MATCHES, display] of [["off", "true", "off"], ["", "false", "''"], ["on", "false", "on"]]) {
    writeFileSync(summary, "");
    const env = { SCHEDULE, REPOSITORY_MATCHES, GITHUB_STEP_SUMMARY: summary };
    const expected = `Automatic deploy skipped (CD_SCHEDULE=${display}, CD_DEPLOY_REPOSITORY matches: ${REPOSITORY_MATCHES})\n`;
    assert.equal(execFileSync("bash", ["-e", "-c", script], { env, encoding: "utf8" }), `::warning::${expected}`);
    assert.equal(readFileSync(summary, "utf8"), expected);
  }
});

test("the deploy job needs a finished plan and a build that did not fail", { skip: workflowSkip }, () => {
  const run = (event, deploy, state, build) => Boolean(admits("deploy", { event, needs: { authorize: { outputs: { deploy } }, plan: { outputs: { state } }, build: { result: build } } }));
  assert.equal(run("schedule", "true", "planned", "success"), true);
  assert.equal(run("workflow_run", "true", "planned", "skipped"), true, "an existing record needs no build");
  assert.equal(run("workflow_dispatch", "true", undefined, "skipped"), true);
  for (const [event, deploy, state, build] of [["schedule", "true", "planned", "failure"], ["schedule", "true", "planned", "cancelled"], ["schedule", "true", "current", "skipped"], ["schedule", "true", "unchanged", "skipped"],
    ["schedule", "true", undefined, "skipped"], ["schedule", "false", undefined, "skipped"], ["workflow_dispatch", undefined, undefined, "skipped"]]) assert.equal(run(event, deploy, state, build), false, `${event} ${deploy} ${state} ${build}`);
});

test("a tick never displaces a manual run or a rerun, and deployments never overlap", { skip: workflowSkip }, () => {
  const group = workflow().match(/^concurrency:\n {2}group: cd-deploy-\$\{\{ (.+) \}\}\n {2}cancel-in-progress: false$/m)[1];
  const of = (event_name, run_attempt, run_id) => new Function("github", `return ${group}`)({ event_name, run_attempt, run_id });
  assert.equal(of("schedule", 1, 5), of("workflow_run", 1, 6));
  assert.equal(new Set([of("schedule", 1, 5), of("schedule", 2, 5), of("workflow_dispatch", 1, 7)]).size, 3);
  for (const name of ["deploy", "verify"]) assert.match(job(name), /^ {4}concurrency:\n {6}group: cd-deploy-e5\n {6}cancel-in-progress: false$/m);
});

test("the cutover step can pull the private images with the job's own token", { skip: workflowSkip }, () => {
  const wf = workflow();
  assert.match(wf, /^ {2}packages: read$/m);
  assert.match(wf, /REGISTRY_AUTH_FILE: \$\{\{ runner\.temp \}\}/);
  assert.ok(wf.indexOf("podman login ghcr.io") > 0 && wf.indexOf("podman login ghcr.io") < wf.indexOf("cd-deploy.mjs cutover"));
});

test("every action the deploy workflow uses is pinned in actions.lock", { skip: workflowSkip }, () => {
  const lock = readFileSync(repoFile(".github/workflows/actions.lock"), "utf8").split("\n    '.github/workflows/cd-deploy.yml':\n")[1]?.split(/\n    '/)[0] ?? "";
  const used = [...new Set([...workflow().matchAll(/uses: ([^.]\S+)/g)].map((m) => m[1]))].sort();
  assert.deepEqual(used, [...lock.matchAll(/- '(\S+)'/g)].map((m) => m[1]).sort());
});

test("only the record job may write deployments, and it runs no repository code", { skip: workflowSkip }, () => {
  const wf = workflow();
  assert.equal((wf.match(/deployments: write/g) ?? []).length, 1);
  const record = job("record").replace(/^ *#.*$/gm, "");
  assert.match(record, /^ {4}permissions:\n {6}deployments: write\n {4}steps:$/m);
  assert.match(record, /^ {4}runs-on: ubuntu-24\.04$/m);
  assert.doesNotMatch(record, /uses:|checkout|node |scripts\//);
  assert.match(job("verify"), /^ {4}outputs:\n {6}served: \$\{\{ steps\.verify\.outputs\.served \}\}$/m);
  assert.match(job("verify"), /id: verify\n[\s\S]*cd-deploy\.mjs verify/);
  assert.match(job("verify"), /!inputs\.dry_run/);
});

test("the record job writes the served SHA to live and to E5 history for a forward cutover", { skip: workflowSkip }, () => {
  const script = job("record").split("        run: |\n")[1].replace(/^ {10}/gm, "");
  const dir = mkdtempSync(join(tmpdir(), "cd-record-"));
  writeFileSync(join(dir, "gh"), `#!/bin/sh\necho "$@" >> "${dir}/calls"\ncase "$*" in *--input*) jq -c . >> "${dir}/bodies"; echo 42;; esac\nexit \${GH_EXIT:-0}\n`, { mode: 0o755 });
  const env = { PATH: `${dir}:${process.env.PATH}`, SERVED_SHA: SHA, GITHUB_REPOSITORY: "acme/fork", GITHUB_SERVER_URL: "https://github.test", GITHUB_RUN_ID: "77" };
  for (const [verified, environments] of [["true", ["live", "e5-production"]], ["false", ["live"]]]) {
    writeFileSync(join(dir, "calls"), "");
    writeFileSync(join(dir, "bodies"), "");
    execFileSync("bash", ["-c", script], { env: { ...env, VERIFIED_CUTOVER: verified } });
    const bodies = readFileSync(join(dir, "bodies"), "utf8").trim().split("\n").map(line => JSON.parse(line));
    assert.deepEqual(bodies, environments.map(environment => ({
      ref: SHA, environment, auto_merge: false, required_contexts: [], production_environment: true,
    })));
    const calls = readFileSync(join(dir, "calls"), "utf8").trim().split("\n");
    assert.equal(calls.length, environments.length * 2);
    for (let i = 0; i < calls.length; i += 2) {
      assert.match(calls[i], /^api repos\/acme\/fork\/deployments /);
      assert.match(calls[i + 1], /^api repos\/acme\/fork\/deployments\/42\/statuses .*state=success/);
      assert.ok(calls[i + 1].includes("log_url=https://github.test/acme/fork/actions/runs/77 "));
    }
  }
  assert.notEqual(spawnSync("bash", ["-c", script], { env: { ...env, VERIFIED_CUTOVER: "true", GH_EXIT: "1" } }).status, 0, "an API failure turns the run red");
});

// ---- review findings on the first head: each case fails without its guard; the healthy control is the deploy test above ----

test("a stopped container is not a healthy deployment, even though its image digest still reads back", async () => {
  const { h, go, read } = e5({ exited: [dg("2")] });
  await assert.rejects(go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "2") }), /web container fe: state exited.*rolled back to/s);
  assert.equal(read().state, "suspended");
  const drift = e5({ exited: [dg("a")] });
  await assert.rejects(drift.go({ sha: drift.h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /E5 differs from the last runner deployment: .*backend container be: state exited/);
});

test("a container that stops during the observation window fails the cutover and restores the predecessor", async () => {
  const exited = [];
  const { h, host, go, read } = e5({ exited });
  let sleeps = 0;
  host.onSleep = () => { if (++sleeps === 2) exited.push(dg("1")); };
  await assert.rejects(go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /observation window.*rolled back to/s);
  assert.deepEqual(host.running, { be: ref("backend", "a"), fe: ref("web", "a") });
  assert.equal(read().state, "suspended");
});

test("a renumbered migration still counts as a new migration: backup first, no rollback", async () => {
  const { h, host, go, read } = e5({ broken: [dg("6")] });
  await assert.rejects(go({ sha: h.renamed, backend: ref("backend", "6"), web: ref("web", "6") }), /rollback blocked: .* adds migrations server\/migrations\/990200_y\.up\.sql/);
  assert.ok(host.calls.includes("/opt/e5/backup"));
  assert.equal(host.calls.filter((c) => c.startsWith("/opt/e5/compose")).length, 1);
  assert.equal(read().state, "suspended");
  const noBackup = e5({ backup: false });
  await assert.rejects(noBackup.go({ sha: noBackup.h.renamed, backend: ref("backend", "6"), web: ref("web", "6") }), /BACKUP/);
});

test("a live but unready E5 (database or migrations) is not a healthy deployment", async () => {
  const { h, go, read } = e5({ unready: [dg("1")] });
  await assert.rejects(go({ sha: h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), /readback found \/readyz: HTTP 503.*rolled back to/);
  assert.equal(read().state, "suspended");
  const late = e5();
  const unhealthy = e5({ unready: [dg("a")] });
  let blocked = false;
  await assert.rejects(unhealthy.go({ sha: unhealthy.h.plain, dryRun: true, plan: true }, {
    baselineBlocked: () => { blocked = true; },
  }), /E5 differs.*readyz/);
  assert.equal(blocked, true);
  assert.deepEqual(mutations(unhealthy.host), []);
  const flaky = e5({ unready: [dg("a")], marker: null });
  await assert.rejects(flaky.go({ sha: flaky.h.plain, backend: ref("backend", "1"), web: ref("web", "1"), adopt: true }), /cannot adopt/);
  assert.equal(await late.go({ sha: late.h.plain, backend: ref("backend", "1"), web: ref("web", "1") }), "deployed");
});


test("configured merger bot deploys slots but cannot dispatch or rerun", () => {
  const bot = "re-cheese-dev[bot]";
  for (const GITHUB_EVENT_NAME of ["schedule", "workflow_run"]) {
    assert.equal(authorize(sched({ GITHUB_EVENT_NAME, DEPLOY_MERGERS: ` other, ${bot} ` }), bot).deploy, "true");
    assert.equal(authorize(sched({ GITHUB_EVENT_NAME }), bot).deploy, "false");
    assert.throws(() => authorize(sched({ GITHUB_EVENT_NAME, DEPLOY_MERGERS: bot, GITHUB_RUN_ATTEMPT: "2", GITHUB_TRIGGERING_ACTOR: bot }), bot), /may not rerun/);
  }
  assert.throws(() => authorize(manual({ DEPLOY_MERGERS: bot, GITHUB_ACTOR: bot, GITHUB_TRIGGERING_ACTOR: bot })), /may not start or rerun/);
  assert.throws(() => authorize(manual({ DEPLOY_MERGERS: bot, GITHUB_RUN_ATTEMPT: "2", GITHUB_TRIGGERING_ACTOR: bot })), /may not start or rerun/);
});


test("additive slot migration rolls back failed readback by digest and suspends", async () => {
  const e = e5({ broken: [dg("7")] });
  await assert.rejects(e.go({ sha: e.h.additive, backend: ref("backend", "7"), web: ref("web", "7"), slot: true }), /rolled back to/);
  assert.deepEqual(e.host.running, { be: ref("backend", "a"), fe: ref("web", "a") });
  assert.equal(e.read().state, "suspended");
  assert.equal(e.read().rolledBackFrom, e.h.additive);
  assert.ok(e.host.calls.includes("/opt/e5/backup"));
});

test("destructive and unknown SQL stop automatic slots before any build or mutation", async () => {
  for (const kind of ["destructive", "migrating", "renamed"]) {
    const e = e5();
    assert.equal(await e.go({ sha: e.h[kind], slot: true, automatic: true, plan: true, dryRun: true }), "approval");
    assert.match(e.logs.join("\n"), /::notice::.*allowed actor runs: gh run rerun/);
    assert.equal(e.read().state, "clear");
    assert.equal(e.host.calls.some(c => /pull|backup|compose/.test(c)), false);
  }
  const safe = e5();
  assert.equal(await safe.go({ sha: safe.h.additive, slot: true, automatic: true, plan: true, dryRun: true }), "planned");
  const rerun = e5();
  assert.equal(await rerun.go({ sha: rerun.h.destructive, slot: true, automatic: false, plan: true, dryRun: true }), "planned");
});


test("SQL compatibility allows only known additive statements, without lexical bypasses", () => {
  const safe = [
    "CREATE TABLE example (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), label text);",
    "CREATE INDEX CONCURRENTLY IF NOT EXISTS example_label ON example(label);",
    "ALTER TABLE example ADD COLUMN IF NOT EXISTS active boolean NOT NULL DEFAULT false;",
    "ALTER TABLE example ADD COLUMN label text DEFAULT 'a; DROP TABLE y; --';",
    "DROP INDEX IF EXISTS example_label;",
    "-- comment\n /* comment */ ALTER TABLE example ADD COLUMN label text;",
    "ALTER TABLE example ADD COLUMN created_at timestamptz DEFAULT now();",
  ];
  for (const sql of safe) assert.equal(mod.additiveSQL(sql), true, sql);
  const unsafe = [
    "DROP TABLE example;", "ALTER TABLE example RENAME TO other;",
    "ALTER TABLE example ALTER COLUMN label TYPE int;", "ALTER TABLE example ALTER COLUMN label SET NOT NULL;",
    "UPDATE example SET label = 'x';", "DO $$ BEGIN END $$;", "GRANT ALL ON example TO public;",
    "ALTER TABLE example ADD COLUMN label text NOT NULL;", "ALTER TABLE example ADD COLUMN label text NOT NULL DEFAULT NULL;",
    "ALTER TABLE example ADD COLUMN id uuid PRIMARY KEY;", "ALTER TABLE example ADD COLUMN id int UNIQUE DEFAULT 1;",
    "CREATE TABLE example AS SELECT dangerous();", "CREATE INDEX idx ON example (dangerous(id));",
    "ALTER TABLE example ADD COLUMN x text DEFAULT dangerous();",
    "ALTER TABLE example DROP CONSTRAINT example_check;",
    "/* outer /* inner */ DROP TABLE y; */", "ALTER TABLE example ADD COLUMN x text; DELETE FROM example;",
    "ALTER TABLE example ADD COLUMN x text DEFAULT E'escape\\\\'; DROP TABLE y;",
  ];
  for (const sql of unsafe) assert.equal(mod.additiveSQL(sql), false, sql);
  assert.equal(mod.additiveSQL("ALTER TABLE example DROP CONSTRAINT example_fk;", new Set(["example.example_fk"])), true);
  assert.equal(mod.additiveSQL("ALTER TABLE other DROP CONSTRAINT example_fk;", new Set(["example.example_fk"])), false);
});

test("workflow wires the merger variable and unsafe plan cannot reach the build", () => {
  assert.match(workflow(), /DEPLOY_MERGERS: \$\{\{ vars.CD_DEPLOY_MERGERS \}\}/);
  assert.match(job("build"), /needs\.plan\.outputs\.state == 'planned'/);
  assert.match(readFileSync(repoFile("scripts/cd-deploy.mjs"), "utf8"), /plan: async \(\) => output\(\{\s*state: await cutover\(\s*\{ \.\.\.slotOptions/);
});

test("manual dispatch still blocks rollback for additive migrations", async () => {
  const e = e5({ broken: [dg("7")] });
  await assert.rejects(e.go({ sha: e.h.additive, backend: ref("backend", "7"), web: ref("web", "7") }), /rollback blocked/);
  assert.equal(e.read().state, "suspended");
  assert.equal(e.read().rolledBackFrom, undefined);
});

test("a slot admits a dropped foreign key only when old SQL proves its declaration", async () => {
  const e = e5();
  assert.equal(await e.go({ sha: e.h.fkDrop, slot: true, automatic: true, plan: true, dryRun: true }), "planned");
});

// Review regression guards (RC-785, review comment 8099013013).
test("review: all seven ordinary additive migrations on main are admitted", () => {
  const dir = repoFile("server/migrations");
  for (const prefix of ["990005_", "990010_", "990011_", "990021_", "990022_", "990023_", "990025_"]) {
    const file = readdirSync(dir).find(f => f.startsWith(prefix) && f.endsWith(".up.sql"));
    assert.ok(file, prefix);
    assert.equal(mod.additiveSQL(readFileSync(join(dir, file), "utf8")), true, file);
  }
});

test("review: foreign key history above one MiB works for slots and manual planning", async () => {
  for (const slot of [true, false]) {
    const e = e5({ largeHistory: true });
    assert.equal(await e.go({ sha: e.h.fkDrop, slot, plan: true, dryRun: true }), "planned");
  }
});

test("review: unmatched quotes refuse SQL", () => {
  assert.equal(mod.additiveSQL("ALTER TABLE example ADD COLUMN x text DEFAULT '"), false);
  assert.equal(mod.additiveSQL("ALTER TABLE example ADD COLUMN x text DEFAULT '--" + String.fromCharCode(92) + "'; DROP TABLE y;"), false);
});

test("review: unique indexes cannot constrain old tables", () => {
  assert.equal(mod.additiveSQL("CREATE UNIQUE INDEX idx ON old_table(id);"), false);
  assert.equal(mod.additiveSQL("CREATE TABLE fresh (id int); CREATE UNIQUE INDEX idx ON fresh(id);"), true);
  assert.equal(mod.additiveSQL("CREATE TABLE IF NOT EXISTS old_table (id int); CREATE UNIQUE INDEX idx ON old_table(id);"), false);
  const created = new Set();
  assert.equal(mod.additiveSQL("CREATE TABLE new_table (id int);", new Set(), created), true);
  assert.equal(mod.additiveSQL("CREATE UNIQUE INDEX idx ON new_table(id);", new Set(), created), true);
  assert.equal(mod.additiveSQL("ALTER TABLE old_table ADD COLUMN x text, DROP COLUMN id;"), false);
  assert.equal(mod.additiveSQL("ALTER TABLE old_table ADD COLUMN x numeric(10, 2), ADD COLUMN y text;"), true);
});

test("SQL line comments end at CR, LF and CRLF before destructive statements", () => {
  for (const newline of ["\r", "\n", "\r\n"]) {
    assert.equal(mod.additiveSQL("-- c" + newline + "; DROP TABLE y"), false);
    assert.equal(mod.additiveSQL("CREATE TABLE n (a int) -- c" + newline + "; DROP TABLE y"), false);
    assert.equal(mod.additiveSQL("-- c" + newline + "CREATE TABLE n (a int);"), true);
  }
});


test("reviewed marker requires a first-line reason and never permits destructive DDL", () => {
  const sql = readFileSync(repoFile("server/migrations/990031_workspace_setup_quarantine.up.sql"), "utf8");
  const mark = "-- old-version-safe: previous code tolerates this schema\n";
  assert.equal(mod.additiveSQL(sql), false);
  assert.equal(mod.additiveSQL(mark + sql), true);
  for (const prefix of ["-- old-version-safe:   \n", "\n" + mark, "-- old-version-safe:\nreason\n"])
    assert.equal(mod.additiveSQL(prefix + sql), false);
  for (const ddl of ["DROP TABLE x", 'DROP TABLE "x"', "ALTER TABLE x DROP COLUMN y", "ALTER TABLE x DROP y", "TRUNCATE x", "ALTER TABLE x RENAME TO y", "ALTER TABLE x ALTER COLUMN y TYPE int", "ALTER TABLE x ALTER y SET DATA TYPE int"])
    assert.equal(mod.additiveSQL(mark + ddl + ";"), false, ddl);
  assert.equal(mod.additiveSQL(mark + "CREATE FUNCTION f() RETURNS void AS $body$ BEGIN DROP TABLE x; END; $body$ LANGUAGE plpgsql;"), true);
  assert.equal(mod.additiveSQL(mark + "CREATE FUNCTION f() RETURNS void AS $$ BEGIN END; $$ LANGUAGE plpgsql; DROP TABLE x;"), false);
  assert.equal(mod.additiveSQL(mark + "/* outer /* inner */ DROP TABLE x; */"), false);
});


test("reviewed trigger plans, deploys and rolls back on slots through the real gate", async () => {
  const e = e5();
  assert.equal(await e.go({ sha: e.h.trigger, slot: true, automatic: true, plan: true, dryRun: true }), "approval");
  assert.equal(await e.go({ sha: e.h.misplaced, slot: true, automatic: true, plan: true, dryRun: true }), "approval");
  assert.equal(await e.go({ sha: e.h.marked, slot: true, automatic: true, plan: true, dryRun: true }), "planned");
  assert.equal(await e.go({ sha: e.h.marked, backend: ref("backend", "9"), web: ref("web", "9"), slot: true }), "deployed");
  const bad = e5({ broken: [dg("9")] });
  await assert.rejects(bad.go({ sha: bad.h.marked, backend: ref("backend", "9"), web: ref("web", "9"), slot: true }), /rolled back to/);
  assert.equal(bad.read().rolledBackFrom, bad.h.marked);
  assert.equal(bad.read().state, "suspended");
});

test("scheduled deploy plans the CLI enrollment migrations only with a reviewed marker", async () => {
  const e = e5();
  const table = "server/migrations/990070_cli_enrollment.up.sql";
  const index = "server/migrations/990071_cli_enrollment_expiry_idx.up.sql";
  const sql = readFileSync(repoFile(table), "utf8");
  const commit = (content, msg) => {
    writeFileSync(join(e.h.dir, table), content);
    writeFileSync(join(e.h.dir, index), readFileSync(repoFile(index)));
    git(e.h.dir, "add", table, index);
    git(e.h.dir, "commit", "-qm", msg);
    return git(e.h.dir, "rev-parse", "HEAD");
  };
  git(e.h.dir, "checkout", "-q", e.h.live);
  const plan = sha => e.go({ sha, slot: true, automatic: true, plan: true, dryRun: true });

  assert.equal(await plan(commit(sql.replace(/^-- old-version-safe:[^\n]*\n/, ""), "unmarked enrollment")), "approval");
  assert.match(e.logs.at(-1), /destructive or unknown migrations: server\/migrations\/990070_cli_enrollment\.up\.sql\./);
  git(e.h.dir, "checkout", "-q", e.h.live);
  assert.equal(await plan(commit(sql, "reviewed enrollment")), "planned");
  const result = JSON.parse(e.logs.at(-1));
  assert.deepEqual(result.migrations, [table, index]);
  assert.equal(result.rollback, "by digest");
});

test("partial index in migration 990114 is additive", () => {
  const path = "server/migrations/990114_runtime_capacity_spill_pending_index.up.sql";
  assert.equal(mod.additiveSQL(readFileSync(repoFile(path), "utf8")), true);
});

test("partial indexes require simple predicates and non-unique keys", () => {
  const index = "CREATE INDEX idx ON jobs(status) WHERE ";
  for (const predicate of [
    "NOT (ready OR value >= -2.5) AND status IN ('a', 'b''s')",
    "a IS NULL OR (b IS NOT NULL AND c <> d)",
    "x=1 AND y!=2 AND z<3 AND w<=4 AND t>0",
    "status NOT IN ('done', 'failed')",
  ]) assert.equal(mod.additiveSQL(index + predicate), true, predicate);
  for (const predicate of [
    "lower(status) = 'queued'", "x IN (f(y))", "x = now()", "x::text = 'a'",
    "x IN (SELECT id FROM jobs)", "ready AND", "(ready", "x IN ()",
    "x + 1 > 0", "x LIKE 'a'", "x = 1; DROP TABLE jobs", "CURRENT_DATE > created",
    "status IS/**/NOTNULL", "x IN (1,)", "ready OR unknown_fn ()",
  ]) assert.equal(mod.additiveSQL(index + predicate), false, predicate);
  assert.equal(mod.additiveSQL("CREATE UNIQUE INDEX idx ON jobs(status) WHERE ready"), false);
});

test("PR migration check fails visibly for an unknown trigger and passes after review", () => {
  const h = history();
  const check = () => spawnSync(process.execPath, [repoFile("scripts/cd-deploy.mjs"), "migrations", h.plain, "--strict"], { cwd: h.dir, encoding: "utf8" });
  git(h.dir, "checkout", "-q", h.trigger);
  const result = check();
  assert.equal(result.status, 1);
  assert.match(result.stderr, /::error::Scheduled deploy.*990600_trigger.up.sql/);
  git(h.dir, "checkout", "-q", h.marked);
  assert.equal(check().status, 0);
  assert.match(result.stderr, /only after Cheese approves.*blocks later scheduled deploys/i);
});

test("migration approval failure is isolated from required CI jobs", () => {
  const ci = readFileSync(repoFile(".github/workflows/ci.yml"), "utf8");
  const jobs = ci.split(/^  (?=[\w-]+:\s*$)/m);
  const strict = jobs.filter(job => job.includes("cd-deploy.mjs migrations"));
  assert.deepEqual(strict.map(job => job.split(":")[0]), ["migration-compatibility"]);
  assert.match(strict[0], /^    if: github\.event_name == 'pull_request'$/m);
  assert.match(strict[0], /fetch-depth: 2/);
  assert.match(strict[0], /contains\(github\.event\.pull_request\.labels\.\*\.name, 'migration-deploy-approved'\)/);
  assert.match(ci, /pull_request:\n    branches: \[main\]\n    types: \[[^\]\n]*\blabeled\b/);
  // No direct or transitive dependency from changes, backend, frontend or their tests.
  assert.equal(ci.match(/\bmigration-compatibility\b/g)?.length, 1);
});

test("migration CI label preserves the warning and the scheduled deploy approval gate", async () => {
  const ci = readFileSync(repoFile(".github/workflows/ci.yml"), "utf8");
  const job = ci.split(/^  (?=[\w-]+:\s*$)/m).find(part => part.startsWith("migration-compatibility:\n"));
  assert.ok(job, "migration compatibility job");
  const step = job.match(/^        run: \|\n((?:^          .*\n)+)/m);
  assert.ok(step, "migration compatibility shell step");
  const script = step[1].replace(/^ {10}/gm, "");
  const e = e5();
  const migration = /server\/migrations\/990600_trigger\.up\.sql/;
  const summary = join(e.state, "migration-summary");
  git(e.h.dir, "checkout", "-q", e.h.trigger);
  symlinkSync(repoFile("scripts"), join(e.h.dir, "scripts"), "junction");

  for (const approved of ["false", "true"]) {
    const result = spawnSync("bash", ["-eo", "pipefail", "-c", script], {
      cwd: e.h.dir,
      encoding: "utf8",
      env: { ...process.env, MIGRATION_DEPLOY_APPROVED: approved, GITHUB_STEP_SUMMARY: summary },
    });
    assert.equal(result.status, approved === "true" ? 0 : 1, result.stderr);
    if (approved === "true") {
      assert.match(result.stdout, migration);
      assert.match(readFileSync(summary, "utf8"), migration);
    } else {
      assert.match(result.stderr, migration);
    }
    assert.equal(await e.go({ sha: e.h.trigger, slot: true, automatic: true, plan: true, dryRun: true }), "approval");
  }
});


for (const sql of ["DO 'BEGIN ALTER TABLE x DROP COLUMN y; END';", "DO LANGUAGE plpgsql 'BEGIN TRUNCATE x; END';"]) {
  test("review P1: refuse marked " + sql, () => {
    assert.equal(mod.additiveSQL("-- old-version-safe: old inserts retain their values\n" + sql), false);
  });
}

test("review P1: marked ON CONFLICT DO NOTHING stays safe", () => {
  assert.equal(mod.additiveSQL("-- old-version-safe: old inserts retain their values\nINSERT INTO x (id) VALUES (1) ON CONFLICT DO NOTHING;"), true);
});


test("review P2: marked constraint relaxation remains compatible across whitespace", () => {
  const mark = "-- old-version-safe: old code does not depend on this constraint\n";
  for (const ddl of ["ALTER TABLE x ALTER COLUMN y DROP DEFAULT;", "ALTER TABLE x ALTER COLUMN y DROP NOT NULL;", "ALTER TABLE x DROP  CONSTRAINT x_check;", "ALTER TABLE x DROP\nCONSTRAINT x_check;"])
    assert.equal(mod.additiveSQL(mark + ddl), true, ddl);
  assert.equal(mod.additiveSQL(mark + "ALTER TABLE x DROP  COLUMN y;"), false);
});

test("review P2: migration notice uses the same known foreign keys as slot planning", () => {
  const h = history();
  git(h.dir, "checkout", "-q", h.fkDrop);
  const notice = () => execFileSync(process.execPath, [repoFile("scripts/cd-deploy.mjs"), "migrations", h.plain], { cwd: h.dir, encoding: "utf8" });
  assert.doesNotMatch(notice(), /::notice::/);
  writeFileSync(join(h.dir, "server/migrations/990501_unknown_fk.up.sql"), "ALTER TABLE y DROP CONSTRAINT unknown_fk;");
  git(h.dir, "add", ".");
  git(h.dir, "commit", "-qm", "unknown constraint drop");
  assert.match(notice(), /::notice::.*990501_unknown_fk.up.sql/);
});

test("comment-only migration modifications pass the slot and CI notice", async () => {
  const e = e5();
  const path = "server/migrations/990050_y.up.sql";
  // Use the already-applied migration as the baseline, as in PR #387.
  git(e.h.dir, "checkout", "-q", e.h.live);
  const sql = readFileSync(join(e.h.dir, path), "utf8");
  writeFileSync(join(e.h.dir, path), "-- old-version-safe: comment only\n" + sql + " -- trailing note\n");
  git(e.h.dir, "commit", "-qam", "annotate applied migration");
  assert.equal(await e.go({ sha: git(e.h.dir, "rev-parse", "HEAD"), automatic: true, slot: true, plan: true, dryRun: true }), "planned");
  assert.deepEqual(JSON.parse(e.logs.at(-1)).migrations, []);
  const output = execFileSync(process.execPath, [repoFile("scripts/cd-deploy.mjs"), "migrations", e.h.live], { cwd: e.h.dir, encoding: "utf8" });
  assert.doesNotMatch(output, /::notice::/);
});

test("slot and CI notice block SQL changes in applied migrations", async () => {
  const path = "server/migrations/990050_y.up.sql";
  const notice = e => execFileSync(process.execPath, [repoFile("scripts/cd-deploy.mjs"), "migrations", e.h.live], { cwd: e.h.dir, encoding: "utf8" });
  const check = async (e, expected) => {
    e.logs.length = 0;
    const sha = git(e.h.dir, "rev-parse", "HEAD");
    assert.equal(await e.go({ sha, automatic: true, slot: true, plan: true, dryRun: true }), expected);
    if (expected === "approval") {
      assert.ok(e.logs.at(-1).includes(path));
      assert.match(notice(e), /::notice::.*990050_y\.up\.sql/);
    } else {
      assert.doesNotMatch(notice(e), /::notice::/);
    }
  };

  const cases = [
    ["SELECT 'it''s -- keep';", "SELECT 'it''s -- changed';"],
    ["SELECT \"column--keep\";", "SELECT \"column--changed\";"],
    ["SELECT $$-- keep\n42$$;", "SELECT $$-- changed\n42$$;"],
    ["SELECT $Body$-- $body$ keep\n42$Body$;", "SELECT $Body$-- $body$ changed\n42$Body$;"],
    ["SELECT 1 - /* nested /* note */ comment */ -2;", "SELECT 1 --2;"],
    ["SELECT 'a'\n'b';", "SELECT 'a' /* note */\n'b';"],
  ];
  for (const [before, after] of cases) {
    const e = e5({ appliedSQL: before + "\n" });
    git(e.h.dir, "checkout", "-q", e.h.live);
    const sqlPath = join(e.h.dir, path);
    writeFileSync(sqlPath, "-- migration note\n" + before + "\n/* outer /* nested */ comment */\n");
    git(e.h.dir, "commit", "-qam", "annotate SQL");
    await check(e, "planned");
    writeFileSync(sqlPath, "-- old-version-safe: SQL changed\n" + after + "\n");
    git(e.h.dir, "commit", "-qam", "change SQL");
    await check(e, "approval");
  }

  const e = e5();
  git(e.h.dir, "checkout", "-q", e.h.live);
  git(e.h.dir, "rm", path);
  git(e.h.dir, "commit", "-qm", "delete migration");
  await check(e, "approval");
  git(e.h.dir, "checkout", "-q", e.h.live);
  git(e.h.dir, "mv", path, "server/migrations/990200_y.up.sql");
  git(e.h.dir, "commit", "-qm", "rename migration");
  await check(e, "approval");
});
