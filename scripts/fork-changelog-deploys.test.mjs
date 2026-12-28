import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { generateEntries, serializeEntries } from "./fork-changelog.mjs";
import { fetchDeployments } from "./fork-changelog-deploys.mjs";
import { fetchChangelog } from "./fork-changelog-fetch.mjs";

const [live, previous, older] = ["c", "b", "a"].map((letter) => letter.repeat(40));
const firstParent = [live, previous, older].map((sha, i) => ({ sha, message: "", time: `2026-12-24T0${8 - i}:00:00+07:00` }));
const pr = (number, mergeSha, body = `Changelog: Change ${number}.`) => ({ number, mergeSha, body, title: "fix: x", headRef: "fix/x", mergedAt: "2026-12-23T18:00:00Z" });

test("each PR belongs to the oldest deploy that holds it, and hidden ones are counted there", () => {
  const result = generateEntries({
    prs: [pr(1, live), pr(2, previous, "no line"), pr(3, older), pr(4, older, "Changelog: none")],
    firstParent,
    deployments: [{ sha: older, createdAt: "2026-12-24T01:00:00Z" }, { sha: older, createdAt: "2026-12-24T03:00:00Z" }, { sha: "f".repeat(40), createdAt: "2026-12-24T02:00:00Z" }],
  });
  assert.deepEqual(result.entries.map((entry) => [entry.number, entry.deploy]), [[3, older], [1, "live"]]);
  assert.deepEqual(result.deploys.map((d) => [d.sha, d.deployedAt, d.hiddenCount, d.live]), [
    [live, "2026-12-24T01:00:00.000Z", 1, true], [older, "2026-12-24T01:00:00.000Z", 1, undefined],
  ]);
  assert.equal(JSON.parse(serializeEntries(result)).deploys.length, 2);
});

const node = (sha, run, job, ...states) => ({
  commitOid: sha,
  statuses: { nodes: states.map((state, i) => ({ state, createdAt: `2026-12-24T0${i}:00:00Z`, logUrl: `https://github.com/o/r/actions/runs/${run}/job/${job}` })) },
});
const answer = (json) => ({ ok: true, status: 200, json: async () => json, headers: new Headers() });
const text = (body) => ({ ok: true, status: 200, text: async () => body, headers: new Headers() });
const runnerLog = (sha) => `2026-12-24T00:00:00.0000000Z   CANDIDATE_SHA: ${sha}\n`.repeat(2);
// logsByJob: what the deploy job's log says it deployed; a number is the HTTP status instead.
const github = (nodes, jobsByRun, logsByJob = {}) => async (url) => {
  if (url.endsWith("/graphql")) return answer({ data: { repository: { deployments: { nodes, pageInfo: { hasNextPage: false } } } } });
  if (url.includes("/pulls?")) return answer([]);
  const log = logsByJob[/jobs\/(\d+)\/logs/.exec(url)?.[1]];
  if (log) return typeof log === "number" ? { ok: false, status: log } : text(runnerLog(log));
  const jobs = jobsByRun[/runs\/(\d+)\/jobs/.exec(url)?.[1]];
  return jobs ? answer({ jobs }) : { ok: false, status: 404 };
};
const jobs = (deployId, verify, name = "deploy") => [{ id: deployId, name, conclusion: "success" }, { id: deployId + 1, name: "verify", conclusion: verify }];

test("a deploy is the deploy job of a run that was not a dry run", async () => {
  const fetchImpl = github([
    node(previous, 2, 20, "SUCCESS", "INACTIVE"), // superseded, still a deploy
    node(previous, 2, 21, "SUCCESS"), // the verify job's own deployment
    node(live, 1, 10, "SUCCESS"), // dry run
    node(older, 3, 30, "FAILURE"),
  ], { 1: jobs(10, "skipped"), 2: jobs(20, "success") }, { 20: previous });
  const result = await fetchDeployments({ token: "t", repository: "o/r", fetchImpl });
  assert.deepEqual(result.map((d) => [d.sha, d.jobId]), [[previous, "20"]]);
});

// GitHub records the workflow's commit on the deployment; a manual run can deploy an older one.
test("the deployed commit is the one the deploy job ran, not the workflow's", async () => {
  const fetchImpl = github([
    node(live, 1, 10, "SUCCESS"), // workflow on a newer commit than the candidate
    node(live, 2, 20, "SUCCESS"), // the same, named by the job
    node(older, 3, 30, "SUCCESS"), // control: both are the same commit
  ], { 1: jobs(10, "success"), 2: jobs(20, "success", `deploy ${previous}`), 3: jobs(30, "success") }, { 10: previous, 30: older });
  const result = await fetchDeployments({ token: "t", repository: "o/r", fetchImpl });
  assert.deepEqual(result.map((d) => [d.sha, d.jobId]), [[previous, "10"], [previous, "20"], [older, "30"]]);
});

test("verified cutover records use the recorded SHA without looking up Actions jobs", async () => {
  const cutover = node(live, 1, 10, "SUCCESS");
  cutover.statuses.nodes[0].logUrl = "https://github.com/o/r/actions/runs/1";
  const legacy = node(live, 2, 20, "SUCCESS");
  const fetchImpl = github([cutover, legacy], { 2: jobs(20, "success", `deploy ${previous}`) });
  const result = await fetchDeployments({ token: "t", repository: "o/r", fetchImpl });
  assert.deepEqual(result.map((d) => d.sha), [live, previous]);
});

test("an expired log drops that deploy and the older ones; any other unknown commit fails the list", async () => {
  const nodes = [node(live, 1, 10, "SUCCESS"), node(live, 2, 20, "SUCCESS"), node(live, 3, 30, "SUCCESS")];
  const runs = { 1: jobs(10, "success"), 2: jobs(20, "success"), 3: jobs(30, "success") };
  const read = (logs) => fetchDeployments({ token: "t", repository: "o/r", fetchImpl: github(nodes, runs, logs), retryDelayMs: 0 });
  assert.deepEqual((await read({ 10: previous, 20: 410, 30: older })).map((d) => d.jobId), ["10"]);
  await assert.rejects(read({ 10: previous, 20: 500, 30: older }), /log of job 20: HTTP 500/);
  await assert.rejects(read({ 10: previous, 20: "no-sha", 30: older }), /log of job 20 does not name one deployed commit/);
});

test("a failed deploy read keeps the entries and drops only the bars", async (context) => {
  const directory = mkdtempSync(join(tmpdir(), "fork-deploys-"));
  context.after(() => rmSync(directory, { recursive: true, force: true }));
  const out = join(directory, "entries.json");
  const warnings = [];
  const fetchImpl = github([node(older, 9, 90, "SUCCESS")], {});
  await fetchChangelog({
    token: "t", out, firstParent, repository: "o/r", fetchImpl, warning: (message) => warnings.push(message),
    deployments: (signal) => fetchDeployments({ token: "t", repository: "o/r", fetchImpl, signal }),
  });
  assert.deepEqual(JSON.parse(readFileSync(out, "utf8")), { entries: [] });
  assert.deepEqual(warnings, ["Deploy bars unavailable for this build: jobs of run 9: HTTP 404"]);
});
