// Reads the deploys of the E5 server from GitHub deployments, for the /changelog deploy
// bars (RC-232). cd-deploy.yml records one deployment for each job that uses the
// environment, also in a dry run: a deploy is the `deploy` job of a run whose `verify`
// job was not skipped. A deployment names the workflow's commit, which may be newer than
// the deployed one, so that comes from the job: its name, or its log for jobs that ran
// before the name had it. Needs `deployments: read` and `actions: read`.
import { execFileSync } from "node:child_process";
import { stamp } from "./cd-qualify.mjs";

const ENVIRONMENT = "e5-production";
// GitHub caps concurrent requests (secondary limit), so job lookups go a few at a time.
const JOB_LOOKUP_CONCURRENCY = 8;

// The version the build stamped on that commit: "<release>-<YYYYMMDD-HHMM of the commit, ICT>".
export function versionLabel(sha, { cwd = process.cwd() } = {}) {
  const git = (...args) => execFileSync("git", ["-C", cwd, ...args], { encoding: "utf8" }).trim();
  try {
    return stamp(JSON.parse(git("show", `${sha}:apps/web/package.json`)).version, git("show", "-s", "--format=%cI", sha));
  } catch {
    return sha.slice(0, 7);
  }
}

// GitHub flips a superseded deployment to INACTIVE, so "latest status" hides prior successes:
// a deployment counts when any status was SUCCESS, dated at the earliest one.
export const deploymentsFromGraphql = (json) =>
  (json?.data?.repository?.deployments?.nodes ?? []).flatMap((node) => {
    const [success] = (node?.statuses?.nodes ?? []).filter((status) => status?.state === "SUCCESS" && status.createdAt)
      .sort((a, b) => Date.parse(a.createdAt) - Date.parse(b.createdAt));
    const [, runId, jobId] = /\/actions\/runs\/(\d+)\/job\/(\d+)/.exec(success?.logUrl ?? "") ?? [];
    return node?.commitOid && jobId ? [{ sha: node.commitOid, createdAt: success.createdAt, runId, jobId }] : [];
  });

const DEPLOY_JOB = /^deploy(?: ([0-9a-f]{40}))?$/;
// The runner prints the job's environment above each step.
const CANDIDATE_LINE = /^\S+\s+CANDIDATE_SHA: ([0-9a-f]{40})\s*$/gm;

// Reads one Actions resource; retries a 403/429/5xx (GitHub's secondary limits) a couple of times.
async function readActions(path, { token, repository, fetchImpl, signal, retryDelayMs }) {
  let response;
  for (let attempt = 0; attempt < 3; attempt += 1) {
    if (attempt) await new Promise((resolve) => setTimeout(resolve, retryDelayMs * attempt));
    response = await fetchImpl(`https://api.github.com/repos/${repository}/actions/${path}`, {
      signal, headers: { Authorization: `Bearer ${token}`, Accept: "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28" },
    });
    if (response.ok || (response.status !== 403 && response.status !== 429 && response.status < 500)) break;
  }
  return response;
}

// The commit a deploy job deployed; undefined once GitHub has deleted its log.
async function deployedSha(jobId, options) {
  const response = await readActions(`jobs/${jobId}/logs`, options);
  if (response.status === 404 || response.status === 410) return undefined;
  if (!response.ok) throw new Error(`log of job ${jobId}: HTTP ${response.status}`);
  const shas = new Set(Array.from((await response.text()).matchAll(CANDIDATE_LINE), (match) => match[1]));
  if (shas.size !== 1) throw new Error(`log of job ${jobId} does not name one deployed commit`);
  return [...shas][0];
}

async function eachLimited(items, task) {
  let next = 0;
  const worker = async () => {
    while (next < items.length) await task(items[next++]);
  };
  await Promise.all(Array.from({ length: Math.min(JOB_LOOKUP_CONCURRENCY, items.length) }, worker));
}

// Drops dry runs and the deployments that the other jobs of a run made, and gives each deploy
// its deployed commit. A run or log that cannot be read fails the whole list: a missing deploy
// would move its changes to the wrong bar. A deleted log ends the list there, so changes of
// that deploy and older ones sit in the oldest bar.
async function realDeploys(deployments, options) {
  const deployJobs = new Map(); // job id -> the commit in its name, if any
  await eachLimited([...new Set(deployments.map((d) => d.runId))], async (run) => {
    // filter=all: a rerun must not drop the deployment of an earlier attempt.
    const response = await readActions(`runs/${run}/jobs?filter=all&per_page=100`, options);
    if (!response.ok) throw new Error(`jobs of run ${run}: HTTP ${response.status}`);
    const jobs = (await response.json()).jobs ?? [];
    if (!jobs.some((job) => job.name === "verify" && job.conclusion !== "skipped")) return;
    for (const job of jobs) {
      const name = DEPLOY_JOB.exec(job.name);
      if (name) deployJobs.set(String(job.id), name[1]);
    }
  });
  const deploys = deployments.filter((d) => deployJobs.has(d.jobId)).map((d) => ({ ...d, sha: deployJobs.get(d.jobId) }));
  await eachLimited(deploys.filter((d) => !d.sha), async (deploy) => {
    deploy.sha = await deployedSha(deploy.jobId, options);
  });
  const unknown = deploys.findIndex((d) => !d.sha);
  return unknown < 0 ? deploys : deploys.slice(0, unknown);
}

// Pages the deployments (newest first) through GraphQL; throws on any failure.
export async function fetchDeployments({ token, repository, fetchImpl = fetch, signal, retryDelayMs = 500 }) {
  const [owner, name] = repository.split("/");
  const query = `query($owner:String!,$name:String!,$after:String){repository(owner:$owner,name:$name){deployments(environments:["${ENVIRONMENT}"],first:100,after:$after,orderBy:{field:CREATED_AT,direction:DESC}){pageInfo{hasNextPage endCursor} nodes{commitOid statuses(first:20){nodes{state createdAt logUrl}}}}}}`;
  const all = [];
  for (let after = null, pages = 0; pages < 20; pages += 1) {
    const response = await fetchImpl("https://api.github.com/graphql", {
      method: "POST", signal,
      headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
      body: JSON.stringify({ query, variables: { owner, name, after } }),
    });
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const json = await response.json();
    if (json.errors?.length) throw new Error(json.errors[0].message);
    if (!json.data?.repository?.deployments) throw new Error("GitHub returned no deployment list");
    all.push(...deploymentsFromGraphql(json));
    const info = json.data.repository.deployments.pageInfo;
    if (!info?.hasNextPage) break;
    after = info.endCursor;
  }
  return realDeploys(all, { token, repository, fetchImpl, signal, retryDelayMs });
}
