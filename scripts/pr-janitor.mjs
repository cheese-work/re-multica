// Refreshes at most one open agent pull request per run by merging its base
// into its head, but only when GitHub itself reports the PR as BEHIND and
// MERGEABLE and a trusted actor has vouched for its risk: a Tier 0 or 1
// commit status on the exact head, or the opt-in label. It never checks out or
// runs pull request code, never merges a PR and never writes to the base
// branch. Everything it cannot prove eligible is skipped with a named reason.
//
// Usage: node scripts/pr-janitor.mjs [--dry-run]
// Env:   GITHUB_TOKEN, GITHUB_REPOSITORY, PR_JANITOR_AGENT_LOGINS (comma list),
//        PR_JANITOR_TRUSTED_ACTORS (comma list; empty means nothing is eligible),
//        PR_JANITOR_BASE (default main), PR_JANITOR_CI_WORKFLOW (default ci.yml),
//        PR_JANITOR_TIER_CONTEXT (default pr-janitor/tier)

import { appendFileSync, realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";

// Any of these labels keeps the janitor away, even with the opt-in label.
const HOLD_LABELS = new Set(["hold", "human-hold", "do-not-merge", "janitor:skip"]);
const TIER2_LABELS = new Set(["tier-2", "tier:2"]);
const OPT_IN_LABEL = "janitor:allow";

const POLLS = 10;
const POLL_MS = 3000;

export function evaluate(pr, policy) {
  const no = (reason) => ({ eligible: false, reason });
  if (pr.isCrossRepository !== false || pr.headOwner !== policy.owner) return no("fork");
  if (pr.authorType !== "Bot" || !policy.agentLogins.includes(pr.authorLogin)) return no("not-agent");
  if (!pr.headRefName?.startsWith(policy.headPrefix)) return no("not-agent-branch");
  if (pr.baseRefName !== policy.baseBranch) return no(`base-${pr.baseRefName}`);
  if (pr.isDraft !== false) return no("draft");
  if (!Array.isArray(pr.labels) || !pr.labelActors) return no("labels-incomplete");

  const labels = pr.labels.map((name) => String(name).toLowerCase());
  const hold = labels.find((name) => HOLD_LABELS.has(name));
  if (hold) return no(`label-${hold}`);
  const trusted = (login) => Boolean(login) && policy.trustedActors.includes(login);
  // The opt-in counts only when the actor who last applied it is trusted.
  const optIn = labels.includes(OPT_IN_LABEL) && trusted(pr.labelActors[OPT_IN_LABEL]);
  if (!optIn && labels.some((name) => TIER2_LABELS.has(name))) return no("tier-2-no-opt-in");

  let reason = "opt-in";
  if (!optIn) {
    // Statuses are bound to the head SHA, so evidence for an older head never
    // counts. GitHub returns the latest status per context, so a later status
    // from an untrusted actor replaces trusted evidence.
    if (!Array.isArray(pr.headStatuses)) return no("evidence-unknown");
    const evidence = pr.headStatuses.find(
      (s) => s.context === policy.tierContext && s.state === "SUCCESS" && trusted(s.creator),
    );
    const tier = /^tier-([0-2])(?![0-9])/.exec(evidence?.description ?? "")?.[1];
    if (tier === "2") return no("tier-2-no-opt-in");
    if (tier !== "0" && tier !== "1") return no("no-tier-evidence");
    reason = `tier-${tier}`;
  }

  if (!/^[0-9a-f]{40}$/.test(pr.headRefOid ?? "")) return no("head-unknown");
  // GitHub's own verdict only. Commit distance is deliberately not consulted:
  // a PR that is behind but reported CLEAN is not refreshed.
  if (pr.mergeStateStatus !== "BEHIND") return no(`state-${pr.mergeStateStatus}`);
  if (pr.mergeable !== "MERGEABLE") return no(`mergeable-${pr.mergeable}`);
  return { eligible: true, reason };
}

export async function run({ api, policy, dryRun, log = console.log, sleep = defaultSleep }) {
  const prs = await api.listOpenPulls();
  let candidate = null;
  for (const pr of [...prs].sort((a, b) => a.number - b.number)) {
    const verdict = evaluate(pr, policy);
    log(`#${pr.number} ${pr.headRefOid?.slice(0, 7) || "-"} ${verdict.eligible ? "eligible" : "skip"}: ${verdict.reason}`);
    if (verdict.eligible && !candidate) candidate = pr;
  }
  if (!candidate) return { outcome: "no-candidate" };

  const { number, headRefName: ref, headRefOid: before } = candidate;
  if (dryRun) return { outcome: "dry-run", number, before };

  // Re-read the PR right before writing: a hold, a new head or lost evidence
  // since the scan means no write this run.
  const fresh = await api.getPull(number);
  if (!fresh) return { outcome: "skipped-recheck", number, before, reason: "gone" };
  const recheck = evaluate(fresh, policy);
  if (!recheck.eligible) return { outcome: "skipped-recheck", number, before, reason: recheck.reason };
  if (fresh.headRefOid !== before) return { outcome: "skipped-stale-head", number, before };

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

  // The update is asynchronous. Wait for the head to move, then make sure the
  // new head is GitHub's merge of the old head and not a racing push.
  let after = null;
  for (let attempt = 0; attempt < POLLS && !after; attempt += 1) {
    const head = await api.headSha(number);
    if (head && head !== before) after = head;
    else await sleep(POLL_MS);
  }
  if (!after) throw new Error(`update-branch #${number} accepted but the head did not move from ${before}`);
  const commit = await api.commit(after);
  if (commit?.parents?.length !== 2 || commit.parents[0] !== before || commit.committer !== "web-flow") {
    return { outcome: "raced", number, ref, before, after };
  }

  // A push made with the workflow's GITHUB_TOKEN does not start pull_request
  // workflows, so CI for the new head is started explicitly and the run it
  // starts is checked against the merge commit.
  const known = new Set((await api.listCiRuns(ref)).map((r) => r.id));
  await api.dispatchCi(ref);
  let ci = null;
  for (let attempt = 0; attempt < POLLS && !ci; attempt += 1) {
    ci = (await api.listCiRuns(ref)).find((r) => !known.has(r.id)) ?? null;
    if (!ci) await sleep(POLL_MS);
  }
  if (!ci) throw new Error(`CI dispatched for ${ref} but no CI run appeared`);
  return { outcome: ci.headSha === after ? "updated" : "updated-ci-raced", number, ref, before, after, ci };
}

function defaultSleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

// Flattens one GraphQL pull request. Labels and head statuses become null
// when GitHub's answer is incomplete or not about the current head.
export function normalizePull(node) {
  const labelPage = node.labels;
  const labels = labelPage && !labelPage.pageInfo?.hasNextPage ? labelPage.nodes.map((l) => l.name) : null;
  const labelActors = {};
  for (const item of node.timelineItems?.nodes ?? []) {
    const name = String(item.label?.name ?? "").toLowerCase();
    if (item.__typename === "LabeledEvent") labelActors[name] = item.actor?.login ?? null;
    if (item.__typename === "UnlabeledEvent") delete labelActors[name];
  }
  const head = node.commits?.nodes?.[0]?.commit;
  const headStatuses =
    head && head.oid === node.headRefOid
      ? (head.status?.contexts ?? []).map((s) => ({
          context: s.context,
          state: s.state,
          description: s.description ?? "",
          creator: s.creator?.login ?? null,
        }))
      : null;
  return {
    number: node.number,
    isDraft: node.isDraft,
    isCrossRepository: node.isCrossRepository,
    headOwner: node.headRepositoryOwner?.login ?? null,
    authorType: node.author?.__typename ?? null,
    authorLogin: node.author?.login ?? null,
    baseRefName: node.baseRefName,
    headRefName: node.headRefName,
    headRefOid: node.headRefOid,
    mergeStateStatus: node.mergeStateStatus,
    mergeable: node.mergeable,
    labels,
    labelActors: node.timelineItems ? labelActors : null,
    headStatuses,
  };
}

const PULL_FIELDS = `
  number isDraft isCrossRepository baseRefName headRefName headRefOid
  mergeStateStatus mergeable
  headRepositoryOwner { login }
  author { __typename login }
  labels(first: 50) { pageInfo { hasNextPage } nodes { name } }
  timelineItems(last: 100, itemTypes: [LABELED_EVENT, UNLABELED_EVENT]) {
    nodes {
      __typename
      ... on LabeledEvent { actor { login } label { name } }
      ... on UnlabeledEvent { actor { login } label { name } }
    }
  }
  commits(last: 1) {
    nodes { commit { oid status { contexts { context state description creator { login } } } } }
  }`;

const LIST_QUERY = `query($owner: String!, $name: String!, $base: String!) {
  repository(owner: $owner, name: $name) {
    pullRequests(states: OPEN, baseRefName: $base, first: 50, orderBy: {field: CREATED_AT, direction: ASC}) {
      pageInfo { hasNextPage }
      nodes { ${PULL_FIELDS} }
    }
  }
}`;

const GET_QUERY = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) { state ${PULL_FIELDS} } }
}`;

export function githubApi({ token, owner, name, base, ciWorkflow, fetchImpl = fetch }) {
  const headers = {
    Authorization: `Bearer ${token}`,
    Accept: "application/vnd.github+json",
    "X-GitHub-Api-Version": "2022-11-28",
  };
  const rest = async (method, path, body) => {
    const response = await fetchImpl(`https://api.github.com/repos/${owner}/${name}${path}`, {
      method,
      headers,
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
  const graphql = async (query, variables) => {
    const response = await fetchImpl("https://api.github.com/graphql", {
      method: "POST",
      headers: { ...headers, "Content-Type": "application/json" },
      body: JSON.stringify({ query, variables: { owner, name, ...variables } }),
    });
    const json = await response.json();
    if (!response.ok || json.errors) throw new Error(`GitHub GraphQL failed: ${JSON.stringify(json.errors ?? json)}`);
    return json.data.repository;
  };

  return {
    async listOpenPulls() {
      const page = (await graphql(LIST_QUERY, { base })).pullRequests;
      if (page.pageInfo.hasNextPage) console.log("warning: more than 50 open pull requests; scanning the oldest 50");
      return page.nodes.map(normalizePull);
    },
    async getPull(number) {
      const node = (await graphql(GET_QUERY, { number })).pullRequest;
      return node?.state === "OPEN" ? normalizePull(node) : null;
    },
    async updateBranch(number, expectedHeadSha) {
      const { status, json } = await rest("PUT", `/pulls/${number}/update-branch`, { expected_head_sha: expectedHeadSha });
      return { status, message: json.message };
    },
    async headSha(number) {
      const { status, json } = await rest("GET", `/pulls/${number}`);
      return status === 200 ? json.head?.sha ?? null : null;
    },
    async commit(sha) {
      const { status, json } = await rest("GET", `/commits/${sha}`);
      if (status !== 200) return null;
      return { parents: (json.parents ?? []).map((p) => p.sha), committer: json.committer?.login ?? null };
    },
    async listCiRuns(ref) {
      const query = `?event=workflow_dispatch&branch=${encodeURIComponent(ref)}&per_page=10`;
      const { status, json } = await rest("GET", `/actions/workflows/${ciWorkflow}/runs${query}`);
      if (status !== 200) throw new Error(`CI run list for ${ref} failed: ${status} ${json.message ?? ""}`.trim());
      return (json.workflow_runs ?? []).map((r) => ({ id: r.id, headSha: r.head_sha, url: r.html_url }));
    },
    async dispatchCi(ref) {
      const { status, json } = await rest("POST", `/actions/workflows/${ciWorkflow}/dispatches`, { ref });
      if (status !== 204) throw new Error(`CI dispatch for ${ref} failed: ${status} ${json.message ?? ""}`.trim());
    },
  };
}

const list = (value) =>
  String(value ?? "")
    .split(",")
    .map((item) => item.trim())
    .filter(Boolean);

async function main() {
  const [owner, name] = String(process.env.GITHUB_REPOSITORY ?? "").split("/");
  const token = process.env.GITHUB_TOKEN;
  if (!owner || !name || !token) throw new Error("GITHUB_REPOSITORY and GITHUB_TOKEN are required");
  const agentLogins = list(process.env.PR_JANITOR_AGENT_LOGINS);
  if (agentLogins.length === 0) throw new Error("PR_JANITOR_AGENT_LOGINS is required");
  const trustedActors = list(process.env.PR_JANITOR_TRUSTED_ACTORS);
  if (trustedActors.length === 0) console.log("warning: PR_JANITOR_TRUSTED_ACTORS is empty; no pull request is eligible");
  const policy = {
    owner,
    baseBranch: process.env.PR_JANITOR_BASE || "main",
    agentLogins,
    headPrefix: "agent/",
    trustedActors,
    tierContext: process.env.PR_JANITOR_TIER_CONTEXT || "pr-janitor/tier",
  };
  const api = githubApi({ token, owner, name, base: policy.baseBranch, ciWorkflow: process.env.PR_JANITOR_CI_WORKFLOW || "ci.yml" });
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
