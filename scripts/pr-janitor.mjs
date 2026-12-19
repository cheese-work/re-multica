// Merges the base into at most one open agent PR per run, only when GitHub
// reports it BEHIND + MERGEABLE and a trusted actor vouched for its risk (a
// Tier 0-1 status on the exact head, or the opt-in label). Never runs PR code,
// merges a PR or writes to the base. Anything unproven is skipped with a reason.
// Usage: node scripts/pr-janitor.mjs [--dry-run]. Configuration: see main().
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
    // Statuses are bound to the head SHA, so older-head evidence never counts; GitHub
    // keeps the latest status per context, so a later untrusted one replaces it.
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
  // GitHub's own verdict only, never commit distance: behind but CLEAN is left alone.
  if (pr.mergeStateStatus !== "BEHIND") return no(`state-${pr.mergeStateStatus}`);
  if (pr.mergeable !== "MERGEABLE") return no(`mergeable-${pr.mergeable}`);
  return { eligible: true, reason };
}

export async function run({ api, policy, dryRun, log = console.log, sleep = defaultSleep }) {
  let candidate = null;
  for (const pr of [...(await api.listOpenPulls())].sort((a, b) => a.number - b.number)) {
    const verdict = evaluate(pr, policy);
    log(`#${pr.number} ${pr.headRefOid?.slice(0, 7) || "-"} ${verdict.eligible ? "eligible" : "skip"}: ${verdict.reason}`);
    if (verdict.eligible && !candidate) candidate = pr;
  }
  if (!candidate) return { outcome: "no-candidate" };
  const { number, headRefName: ref, headRefOid: before } = candidate;
  if (dryRun) return { outcome: "dry-run", number, before };

  // Re-read right before writing: a new hold, head or lost evidence means no write.
  const fresh = await api.getPull(number);
  if (!fresh) return { outcome: "skipped-recheck", number, before, reason: "gone" };
  const recheck = evaluate(fresh, policy);
  if (!recheck.eligible) return { outcome: "skipped-recheck", number, before, reason: recheck.reason };
  if (fresh.headRefOid !== before) return { outcome: "skipped-stale-head", number, before };
  const expectedBase = fresh.baseHeadOid;
  if (!/^[0-9a-f]{40}$/.test(expectedBase ?? "")) return { outcome: "skipped-recheck", number, before, reason: "base-unknown" };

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

  // Async update: wait for the head to move, then require GitHub's merge of the
  // old head and the rechecked base, not a racing push or a base that moved.
  let after = null;
  for (let attempt = 0; attempt < POLLS && !after; attempt += 1) {
    const head = await api.headSha(number);
    if (head && head !== before) after = head;
    else await sleep(POLL_MS);
  }
  if (!after) throw new Error(`update-branch #${number} accepted but the head did not move from ${before}`);
  const commit = await api.commit(after);
  const [first, second] = commit?.parents ?? [];
  if (commit?.parents.length !== 2 || first !== before || second !== expectedBase || commit.committer !== "web-flow") {
    return { outcome: "raced", number, ref, before, after, expectedBase };
  }

  // A GITHUB_TOKEN push starts no pull_request CI: dispatch it, check its head.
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

const defaultSleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// Flattens a GraphQL PR; labels/statuses are null if incomplete or not on the head.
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
      ? (head.status?.contexts ?? []).map(({ context, state, description, creator }) => ({
          context, state, description: description ?? "", creator: creator?.login ?? null }))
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
    baseHeadOid: node.baseRef?.target?.oid ?? null,
    mergeStateStatus: node.mergeStateStatus,
    mergeable: node.mergeable,
    labels,
    labelActors: node.timelineItems ? labelActors : null,
    headStatuses,
  };
}

const PULL_FIELDS = `number isDraft isCrossRepository baseRefName baseRef { target { oid } } headRefName headRefOid mergeStateStatus mergeable
  headRepositoryOwner { login } author { __typename login }
  labels(first: 50) { pageInfo { hasNextPage } nodes { name } }
  timelineItems(last: 100, itemTypes: [LABELED_EVENT, UNLABELED_EVENT]) { nodes { __typename
    ... on LabeledEvent { actor { login } label { name } } ... on UnlabeledEvent { actor { login } label { name } } } }
  commits(last: 1) { nodes { commit { oid status { contexts { context state description creator { login } } } } } }`;
const LIST_QUERY = `query($owner: String!, $name: String!, $base: String!) { repository(owner: $owner, name: $name) {
  pullRequests(states: OPEN, baseRefName: $base, first: 50, orderBy: {field: CREATED_AT, direction: ASC}) {
    pageInfo { hasNextPage } nodes { ${PULL_FIELDS} } } } }`;
const GET_QUERY = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) { state ${PULL_FIELDS} } } }`;

export function githubApi({ token, owner, name, base, ciWorkflow, fetchImpl = fetch }) {
  const headers = { Authorization: `Bearer ${token}`, Accept: "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28" };
  const rest = async (method, path, body) => {
    const url = `https://api.github.com/repos/${owner}/${name}${path}`;
    const response = await fetchImpl(url, { method, headers, body: body ? JSON.stringify(body) : undefined });
    const text = await response.text();
    try {
      return { status: response.status, json: text ? JSON.parse(text) : {} };
    } catch {
      return { status: response.status, json: { message: text } };
    }
  };
  const fail = (what, { status, json }) => new Error(`${what} failed: ${status} ${json.message ?? ""}`.trim());
  const graphql = async (query, variables) => {
    const body = JSON.stringify({ query, variables: { owner, name, ...variables } });
    const response = await fetchImpl("https://api.github.com/graphql", { method: "POST", headers, body });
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
      return status === 200 ? { parents: (json.parents ?? []).map((p) => p.sha), committer: json.committer?.login ?? null } : null;
    },
    async listCiRuns(ref) {
      const result = await rest("GET", `/actions/workflows/${ciWorkflow}/runs?event=workflow_dispatch&branch=${encodeURIComponent(ref)}&per_page=10`);
      if (result.status !== 200) throw fail(`CI run list for ${ref}`, result);
      return (result.json.workflow_runs ?? []).map((r) => ({ id: r.id, headSha: r.head_sha, url: r.html_url }));
    },
    async dispatchCi(ref) {
      const result = await rest("POST", `/actions/workflows/${ciWorkflow}/dispatches`, { ref });
      if (result.status !== 204) throw fail(`CI dispatch for ${ref}`, result);
    },
  };
}

// Env: GITHUB_TOKEN, GITHUB_REPOSITORY, PR_JANITOR_AGENT_LOGINS and
// PR_JANITOR_TRUSTED_ACTORS (comma lists; no trusted actor means nothing is
// eligible), PR_JANITOR_BASE, PR_JANITOR_CI_WORKFLOW, PR_JANITOR_TIER_CONTEXT.
async function main() {
  const env = process.env;
  const list = (value) => String(value ?? "").split(",").map((item) => item.trim()).filter(Boolean);
  const [owner, name] = String(env.GITHUB_REPOSITORY ?? "").split("/");
  if (!owner || !name || !env.GITHUB_TOKEN) throw new Error("GITHUB_REPOSITORY and GITHUB_TOKEN are required");
  const agentLogins = list(env.PR_JANITOR_AGENT_LOGINS);
  if (agentLogins.length === 0) throw new Error("PR_JANITOR_AGENT_LOGINS is required");
  const trustedActors = list(env.PR_JANITOR_TRUSTED_ACTORS);
  if (trustedActors.length === 0) console.log("warning: PR_JANITOR_TRUSTED_ACTORS is empty; no pull request is eligible");
  const baseBranch = env.PR_JANITOR_BASE || "main";
  const tierContext = env.PR_JANITOR_TIER_CONTEXT || "pr-janitor/tier";
  const policy = { owner, baseBranch, agentLogins, headPrefix: "agent/", trustedActors, tierContext };
  const ciWorkflow = env.PR_JANITOR_CI_WORKFLOW || "ci.yml";
  const api = githubApi({ token: env.GITHUB_TOKEN, owner, name, base: baseBranch, ciWorkflow });
  const dryRun = process.argv.includes("--dry-run");
  const line = `pr-janitor ${dryRun ? "(dry run) " : ""}${JSON.stringify(await run({ api, policy, dryRun }))}`;
  console.log(line);
  if (env.GITHUB_STEP_SUMMARY) appendFileSync(env.GITHUB_STEP_SUMMARY, `${line}\n`);
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  main().catch((error) => {
    console.error(error.message);
    process.exit(1);
  });
}
