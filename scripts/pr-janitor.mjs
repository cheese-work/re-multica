// Refreshes at most one open agent pull request per run by merging its base
// into its head, but only when GitHub itself reports the PR as BEHIND and
// MERGEABLE. It never checks out or runs pull request code, never merges a PR
// and never writes to the base branch. Everything it cannot prove eligible is
// skipped with a named reason.
//
// Usage: node scripts/pr-janitor.mjs [--dry-run]
// Env:   GITHUB_TOKEN, GITHUB_REPOSITORY, PR_JANITOR_BASE (default main),
//        PR_JANITOR_AGENT_LOGINS (comma list), PR_JANITOR_CI_WORKFLOW (default ci.yml)

import { appendFileSync, realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";

// Any of these labels keeps the janitor away, even with the opt-in label.
const HOLD_LABELS = new Set(["hold", "human-hold", "do-not-merge", "janitor:skip"]);
const TIER2_LABELS = new Set(["tier-2", "tier:2"]);
const OPT_IN_LABEL = "janitor:allow";

const HEAD_POLLS = 10;
const HEAD_POLL_MS = 3000;

export function evaluate(pr, policy) {
  const no = (reason) => ({ eligible: false, reason });
  if (pr.isCrossRepository !== false || pr.headRepositoryOwner?.login !== policy.owner) return no("fork");
  if (pr.author?.__typename !== "Bot" || !policy.agentLogins.includes(pr.author.login)) return no("not-agent");
  if (!pr.headRefName?.startsWith(policy.headPrefix)) return no("not-agent-branch");
  if (pr.baseRefName !== policy.baseBranch) return no(`base-${pr.baseRefName}`);
  if (pr.isDraft !== false) return no("draft");
  if (!Array.isArray(pr.labels?.nodes)) return no("labels-unknown");
  const labels = pr.labels.nodes.map((label) => String(label.name).toLowerCase());
  const hold = labels.find((name) => HOLD_LABELS.has(name));
  if (hold) return no(`label-${hold}`);
  if (labels.some((name) => TIER2_LABELS.has(name)) && !labels.includes(OPT_IN_LABEL)) {
    return no("tier-2-no-opt-in");
  }
  if (!/^[0-9a-f]{40}$/.test(pr.headRefOid ?? "")) return no("head-unknown");
  // GitHub's own verdict only. Commit distance is deliberately not consulted:
  // a PR that is behind but reported CLEAN is not refreshed.
  if (pr.mergeStateStatus !== "BEHIND") return no(`state-${pr.mergeStateStatus}`);
  if (pr.mergeable !== "MERGEABLE") return no(`mergeable-${pr.mergeable}`);
  return { eligible: true, reason: "behind-mergeable" };
}

export async function run({ api, policy, dryRun, log = console.log, sleep = defaultSleep }) {
  const prs = await api.listOpenPulls();
  let candidate = null;
  for (const pr of [...prs].sort((a, b) => a.number - b.number)) {
    const verdict = evaluate(pr, policy);
    log(`#${pr.number} ${pr.headRefOid?.slice(0, 7) ?? "-"} ${verdict.eligible ? "eligible" : "skip"}: ${verdict.reason}`);
    if (verdict.eligible && !candidate) candidate = pr;
  }
  if (!candidate) return { outcome: "no-candidate" };

  const { number, headRefName: ref, headRefOid: before } = candidate;
  if (dryRun) return { outcome: "dry-run", number, before };

  const response = await api.updateBranch(number, before);
  if (response.status === 422) {
    const message = String(response.message ?? "");
    if (/expected head sha/i.test(message)) return { outcome: "skipped-stale-head", number, before };
    if (/conflict/i.test(message)) return { outcome: "skipped-conflict", number, before };
    if (/no new commits/i.test(message)) return { outcome: "skipped-up-to-date", number, before };
  }
  if (response.status !== 202) {
    throw new Error(`update-branch #${number} refused: ${response.status} ${response.message ?? ""}`.trim());
  }

  // The update is asynchronous. CI is dispatched only once the new head is
  // visible, so it never runs against the head that was just replaced.
  let after = null;
  for (let attempt = 0; attempt < HEAD_POLLS; attempt += 1) {
    const head = await api.headSha(number);
    if (head && head !== before) {
      after = head;
      break;
    }
    await sleep(HEAD_POLL_MS);
  }
  if (!after) throw new Error(`update-branch #${number} accepted but the head did not move from ${before}`);

  // A push made with the workflow's GITHUB_TOKEN does not start pull_request
  // workflows, so CI for the new head is started explicitly.
  await api.dispatchCi(ref);
  return { outcome: "updated", number, ref, before, after };
}

function defaultSleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

const LIST_QUERY = `query($owner: String!, $name: String!, $base: String!) {
  repository(owner: $owner, name: $name) {
    pullRequests(states: OPEN, baseRefName: $base, first: 100, orderBy: {field: CREATED_AT, direction: ASC}) {
      pageInfo { hasNextPage }
      nodes {
        number isDraft isCrossRepository baseRefName headRefName headRefOid
        mergeStateStatus mergeable
        headRepositoryOwner { login }
        author { __typename login }
        labels(first: 50) { nodes { name } }
      }
    }
  }
}`;

export function githubApi({ token, owner, name, base, ciWorkflow, fetchImpl = fetch }) {
  const rest = async (method, path, body) => {
    const response = await fetchImpl(`https://api.github.com/repos/${owner}/${name}${path}`, {
      method,
      headers: {
        Authorization: `Bearer ${token}`,
        Accept: "application/vnd.github+json",
        "X-GitHub-Api-Version": "2022-11-28",
      },
      body: body ? JSON.stringify(body) : undefined,
    });
    const text = await response.text();
    let json = {};
    try {
      json = text ? JSON.parse(text) : {};
    } catch {
      json = { message: text };
    }
    return { status: response.status, json };
  };

  return {
    async listOpenPulls() {
      const response = await fetchImpl("https://api.github.com/graphql", {
        method: "POST",
        headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
        body: JSON.stringify({ query: LIST_QUERY, variables: { owner, name, base } }),
      });
      const json = await response.json();
      if (!response.ok || json.errors) throw new Error(`pull request scan failed: ${JSON.stringify(json.errors ?? json)}`);
      const page = json.data.repository.pullRequests;
      if (page.pageInfo.hasNextPage) console.log("warning: more than 100 open pull requests; scanning the oldest 100");
      return page.nodes;
    },
    async updateBranch(number, expectedHeadSha) {
      const { status, json } = await rest("PUT", `/pulls/${number}/update-branch`, { expected_head_sha: expectedHeadSha });
      return { status, message: json.message };
    },
    async headSha(number) {
      const { status, json } = await rest("GET", `/pulls/${number}`);
      return status === 200 ? json.head?.sha ?? null : null;
    },
    async dispatchCi(ref) {
      const { status, json } = await rest("POST", `/actions/workflows/${ciWorkflow}/dispatches`, { ref });
      if (status !== 204) throw new Error(`CI dispatch for ${ref} failed: ${status} ${json.message ?? ""}`.trim());
    },
  };
}

async function main() {
  const [owner, name] = String(process.env.GITHUB_REPOSITORY ?? "").split("/");
  const token = process.env.GITHUB_TOKEN;
  if (!owner || !name || !token) throw new Error("GITHUB_REPOSITORY and GITHUB_TOKEN are required");
  const agentLogins = String(process.env.PR_JANITOR_AGENT_LOGINS ?? "")
    .split(",")
    .map((login) => login.trim())
    .filter(Boolean);
  if (agentLogins.length === 0) throw new Error("PR_JANITOR_AGENT_LOGINS is required");
  const policy = { owner, baseBranch: process.env.PR_JANITOR_BASE || "main", agentLogins, headPrefix: "agent/" };
  const api = githubApi({
    token,
    owner,
    name,
    base: policy.baseBranch,
    ciWorkflow: process.env.PR_JANITOR_CI_WORKFLOW || "ci.yml",
  });
  const dryRun = process.argv.includes("--dry-run");
  const result = await run({ api, policy, dryRun });
  const line = `pr-janitor ${dryRun ? "(dry run) " : ""}${JSON.stringify(result)}`;
  console.log(line);
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, `${line}\n`);
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  main().catch((error) => {
    console.error(error.message);
    process.exit(1);
  });
}
