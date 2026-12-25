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
const github = (nodes, jobsByRun) => async (url) => {
  if (url.endsWith("/graphql")) return answer({ data: { repository: { deployments: { nodes, pageInfo: { hasNextPage: false } } } } });
  if (url.includes("/pulls?")) return answer([]);
  const jobs = jobsByRun[/runs\/(\d+)\/jobs/.exec(url)?.[1]];
  return jobs ? answer({ jobs }) : { ok: false, status: 404 };
};
const jobs = (deployId, verify) => [{ id: deployId, name: "deploy", conclusion: "success" }, { id: deployId + 1, name: "verify", conclusion: verify }];

test("a deploy is the deploy job of a run that was not a dry run", async () => {
  const fetchImpl = github([
    node(previous, 2, 20, "SUCCESS", "INACTIVE"), // superseded, still a deploy
    node(previous, 2, 21, "SUCCESS"), // the verify job's own deployment
    node(live, 1, 10, "SUCCESS"), // dry run
    node(older, 3, 30, "FAILURE"),
  ], { 1: jobs(10, "skipped"), 2: jobs(20, "success") });
  const result = await fetchDeployments({ token: "t", repository: "o/r", fetchImpl });
  assert.deepEqual(result.map((d) => [d.sha, d.jobId]), [[previous, "20"]]);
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
