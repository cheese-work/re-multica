import assert from "node:assert/strict";
import { test } from "node:test";

import { evaluate, normalizePull, run } from "./pr-janitor.mjs";

const HEAD = "1".repeat(40);
const MERGE = "2".repeat(40);
const OTHER = "3".repeat(40);
const BASE = "4".repeat(40);

const policy = {
  owner: "cheese-work",
  baseBranch: "main",
  agentLogins: ["re-cheese-dev"],
  headPrefix: "agent/",
  trustedActors: ["maintainer"],
  tierContext: "pr-janitor/tier",
};

const tier = (description, creator = "maintainer", state = "SUCCESS", context = "pr-janitor/tier") => ({
  context,
  state,
  description,
  creator,
});

// A same-repo agent PR GitHub reports as BEHIND + MERGEABLE, with a trusted
// Tier 1 status on its exact head.
function pr(overrides = {}) {
  return {
    number: 9,
    isDraft: false,
    isCrossRepository: false,
    headOwner: "cheese-work",
    authorType: "Bot",
    authorLogin: "re-cheese-dev",
    baseRefName: "main",
    headRefName: "agent/devpool/abc",
    headRefOid: HEAD,
    baseHeadOid: BASE,
    mergeStateStatus: "BEHIND",
    mergeable: "MERGEABLE",
    labels: [],
    labelActors: {},
    headStatuses: [tier("tier-1")],
    ...overrides,
  };
}

// Scripted GitHub: every call is recorded; writes are `update` and `dispatch`.
function fakeApi({
  prs,
  fresh,
  update = { status: 202 },
  heads = [MERGE],
  commit = { parents: [HEAD, BASE], committer: "web-flow" },
  runs = [[], [{ id: 7, headSha: MERGE, url: "https://example.test/runs/7" }]],
} = {}) {
  const calls = [];
  const headQueue = [...heads];
  const runQueue = [...runs];
  return {
    calls,
    async listOpenPulls() {
      calls.push(["list"]);
      return prs;
    },
    async getPull(number) {
      calls.push(["get", number]);
      return fresh ?? prs.find((p) => p.number === number);
    },
    async updateBranch(number, expectedHeadSha) {
      calls.push(["update", number, expectedHeadSha]);
      return update;
    },
    async headSha(number) {
      calls.push(["head", number]);
      return headQueue.length ? headQueue.shift() : HEAD;
    },
    async commit(sha) {
      calls.push(["commit", sha]);
      return commit;
    },
    async listCiRuns(ref) {
      calls.push(["runs", ref]);
      return runQueue.length > 1 ? runQueue.shift() : runQueue[0] ?? [];
    },
    async dispatchCi(ref) {
      calls.push(["dispatch", ref]);
    },
  };
}

const quiet = { log() {}, sleep: async () => {} };
const writes = (api) => api.calls.filter(([k]) => k === "update" || k === "dispatch");
const go = (api) => run({ api, policy, dryRun: false, ...quiet });

test("trusted Tier 0 or 1 evidence on the exact head makes a BEHIND + MERGEABLE PR eligible", () => {
  assert.deepEqual(evaluate(pr(), policy), { eligible: true, reason: "tier-1" });
  assert.deepEqual(evaluate(pr({ headStatuses: [tier("tier-0 docs only")] }), policy), {
    eligible: true,
    reason: "tier-0",
  });
});

test("an authorized opt-in label stands in for tier evidence", () => {
  const optIn = pr({ labels: ["janitor:allow"], labelActors: { "janitor:allow": "maintainer" }, headStatuses: [] });
  assert.deepEqual(evaluate(optIn, policy), { eligible: true, reason: "opt-in" });
});

test("re-multica #5 replay: CLEAN despite drift is skipped, commit distance is never used", () => {
  const five = pr({ number: 5, headRefOid: "966c6562850e59d5252b5eab6dbda3397f966c0e", mergeStateStatus: "CLEAN", behindBy: 10 });
  assert.deepEqual(evaluate(five, policy), { eligible: false, reason: "state-CLEAN" });
});

test("missing, stale, untrusted or Tier 2 evidence is never enough", () => {
  const cases = [
    [{ headStatuses: [] }, "no-tier-evidence"],
    [{ headStatuses: null }, "evidence-unknown"],
    [{ headStatuses: [tier("tier-1", "someone")] }, "no-tier-evidence"],
    [{ headStatuses: [tier("tier-1", "maintainer", "PENDING")] }, "no-tier-evidence"],
    [{ headStatuses: [tier("tier-1", "maintainer", "SUCCESS", "other/tier")] }, "no-tier-evidence"],
    [{ headStatuses: [tier("tier-12")] }, "no-tier-evidence"],
    [{ headStatuses: [tier("tier-2")] }, "tier-2-no-opt-in"],
    [{ labels: [], labelActors: {}, headStatuses: [], authorLogin: "re-cheese-dev" }, "no-tier-evidence"],
    [{ labels: ["janitor:allow"], labelActors: { "janitor:allow": "someone" }, headStatuses: [] }, "no-tier-evidence"],
    [{ labels: ["janitor:allow"], labelActors: {}, headStatuses: [] }, "no-tier-evidence"],
    [{ labels: ["tier-2"], labelActors: { "tier-2": "anyone" } }, "tier-2-no-opt-in"],
  ];
  for (const [overrides, reason] of cases) {
    assert.deepEqual(evaluate(pr(overrides), policy), { eligible: false, reason }, reason);
  }
  assert.deepEqual(evaluate(pr(), { ...policy, trustedActors: [] }), { eligible: false, reason: "no-tier-evidence" });
});

test("ineligible PRs fail closed with a named reason", () => {
  const cases = [
    [{ isCrossRepository: true }, "fork"],
    [{ headOwner: "someone" }, "fork"],
    [{ headOwner: null }, "fork"],
    [{ authorType: "User" }, "not-agent"],
    [{ authorLogin: "dependabot" }, "not-agent"],
    [{ headRefName: "feature/x" }, "not-agent-branch"],
    [{ baseRefName: "release" }, "base-release"],
    [{ isDraft: true }, "draft"],
    [{ labels: null }, "labels-incomplete"],
    [{ labelActors: null }, "labels-incomplete"],
    [{ labels: ["hold"] }, "label-hold"],
    [{ labels: ["Human-Hold"] }, "label-human-hold"],
    [{ labels: ["janitor:skip"] }, "label-janitor:skip"],
    [{ labels: ["hold", "janitor:allow"], labelActors: { "janitor:allow": "maintainer" } }, "label-hold"],
    [{ headRefOid: "" }, "head-unknown"],
    [{ mergeStateStatus: "DIRTY", mergeable: "CONFLICTING" }, "state-DIRTY"],
    [{ mergeable: "CONFLICTING" }, "mergeable-CONFLICTING"],
    [{ mergeable: "UNKNOWN" }, "mergeable-UNKNOWN"],
    [{ mergeStateStatus: "UNKNOWN" }, "state-UNKNOWN"],
  ];
  for (const [overrides, reason] of cases) {
    assert.deepEqual(evaluate(pr(overrides), policy), { eligible: false, reason }, reason);
  }
});

test("normalizing GitHub data drops evidence that is incomplete or not on the head", () => {
  const node = {
    number: 9,
    isDraft: false,
    isCrossRepository: false,
    baseRefName: "main",
    headRefName: "agent/devpool/abc",
    headRefOid: HEAD,
    baseRefOid: OTHER,
    baseRef: { target: { oid: BASE } },
    mergeStateStatus: "BEHIND",
    mergeable: "MERGEABLE",
    headRepositoryOwner: { login: "cheese-work" },
    author: { __typename: "Bot", login: "re-cheese-dev" },
    labels: { pageInfo: { hasNextPage: false }, nodes: [{ name: "janitor:allow" }] },
    timelineItems: {
      nodes: [
        { __typename: "LabeledEvent", actor: { login: "someone" }, label: { name: "janitor:allow" } },
        { __typename: "UnlabeledEvent", actor: { login: "x" }, label: { name: "janitor:allow" } },
        { __typename: "LabeledEvent", actor: { login: "maintainer" }, label: { name: "janitor:allow" } },
      ],
    },
    commits: {
      nodes: [
        {
          commit: {
            oid: HEAD,
            status: { contexts: [{ context: "pr-janitor/tier", state: "SUCCESS", description: "tier-1", creator: { login: "maintainer" } }] },
          },
        },
      ],
    },
  };
  const ok = normalizePull(node);
  assert.deepEqual(ok.labels, ["janitor:allow"]);
  assert.deepEqual(ok.labelActors, { "janitor:allow": "maintainer" });
  assert.deepEqual(ok.headStatuses, [tier("tier-1")]);
  assert.equal(ok.headOwner, "cheese-work");
  // The PR's recorded base commit is not the base tip GitHub merges in.
  assert.equal(ok.baseHeadOid, BASE);

  const moreLabels = normalizePull({ ...node, labels: { ...node.labels, pageInfo: { hasNextPage: true } } });
  assert.equal(moreLabels.labels, null);
  assert.equal(evaluate(moreLabels, policy).reason, "labels-incomplete");

  const stale = normalizePull({ ...node, commits: { nodes: [{ commit: { ...node.commits.nodes[0].commit, oid: OTHER } }] } });
  assert.equal(stale.headStatuses, null);
  assert.equal(evaluate({ ...stale, labels: [] }, policy).reason, "evidence-unknown");

  assert.equal(normalizePull({ ...node, commits: { nodes: [{ commit: { oid: HEAD, status: null } }] } }).headStatuses.length, 0);
});

test("one update per run against the rechecked head, then CI on the merge commit", async () => {
  const api = fakeApi({ prs: [pr({ number: 12 }), pr({ number: 10 }), pr({ number: 11, mergeStateStatus: "CLEAN" })] });
  const result = await go(api);
  assert.deepEqual(writes(api), [
    ["update", 10, HEAD],
    ["dispatch", "agent/devpool/abc"],
  ]);
  assert.deepEqual(
    { outcome: result.outcome, number: result.number, before: result.before, after: result.after, ci: result.ci },
    { outcome: "updated", number: 10, before: HEAD, after: MERGE, ci: { id: 7, headSha: MERGE, url: "https://example.test/runs/7" } },
  );
  assert.ok(api.calls.findIndex(([k]) => k === "get") < api.calls.findIndex(([k]) => k === "update"));
});

test("dry run and an empty scan write nothing", async () => {
  const dry = fakeApi({ prs: [pr()] });
  assert.equal((await run({ api: dry, policy, dryRun: true, ...quiet })).outcome, "dry-run");
  assert.deepEqual(writes(dry), []);

  const none = fakeApi({ prs: [pr({ headStatuses: [] }), pr({ number: 3, labels: null })] });
  assert.equal((await go(none)).outcome, "no-candidate");
  assert.deepEqual(writes(none), []);
});

test("a hold, a new head or lost evidence between scan and write means zero writes", async () => {
  const cases = [
    [pr({ labels: ["hold"] }), "skipped-recheck", "label-hold"],
    [pr({ labels: null }), "skipped-recheck", "labels-incomplete"],
    [pr({ headStatuses: null }), "skipped-recheck", "evidence-unknown"],
    [pr({ mergeStateStatus: "CLEAN" }), "skipped-recheck", "state-CLEAN"],
    [pr({ headRefOid: OTHER }), "skipped-stale-head", undefined],
    [pr({ baseHeadOid: null }), "skipped-recheck", "base-unknown"],
    [null, "skipped-recheck", "gone"],
  ];
  for (const [fresh, outcome, reason] of cases) {
    const api = fakeApi({ prs: [pr()], fresh: fresh ?? { gone: true } });
    if (fresh === null) api.getPull = async () => null;
    const result = await go(api);
    assert.equal(result.outcome, outcome, String(reason));
    assert.equal(result.reason, reason);
    assert.deepEqual(writes(api), [], String(reason));
  }
});

test("a stale head SHA at write time is skipped without CI or retry", async () => {
  const api = fakeApi({ prs: [pr()], update: { status: 422, message: "expected head sha didn't match current head ref." } });
  assert.equal((await go(api)).outcome, "skipped-stale-head");
  assert.deepEqual(writes(api), [["update", 9, HEAD]]);
});

test("a conflict found during update leaves the PR to the conflict path", async () => {
  const api = fakeApi({ prs: [pr()], update: { status: 422, message: "merge conflict between base and head" } });
  assert.equal((await go(api)).outcome, "skipped-conflict");
  assert.deepEqual(writes(api).map(([k]) => k), ["update"]);
});

test("a PR already refreshed by someone else is skipped", async () => {
  const api = fakeApi({ prs: [pr()], update: { status: 422, message: "There are no new commits on the base branch." } });
  assert.equal((await go(api)).outcome, "skipped-up-to-date");
  assert.deepEqual(writes(api).map(([k]) => k), ["update"]);
});

test("any other refusal fails the run loudly and dispatches nothing", async () => {
  const api = fakeApi({ prs: [pr()], update: { status: 403, message: "Resource not accessible by integration" } });
  await assert.rejects(go(api), /403 Resource not accessible/);
  assert.deepEqual(writes(api).map(([k]) => k), ["update"]);
});

test("an accepted update whose head never moves does not dispatch CI on the old head", async () => {
  const api = fakeApi({ prs: [pr()], heads: [] });
  await assert.rejects(go(api), /head did not move/);
  assert.deepEqual(writes(api).map(([k]) => k), ["update"]);
});

test("a racing push or a merge of an unexpected base is not the update and gets no CI dispatch", async () => {
  const cases = [
    { parents: [OTHER], committer: "someone" },
    { parents: [OTHER, BASE], committer: "web-flow" },
    { parents: [HEAD, BASE], committer: "someone" },
    { parents: [HEAD, OTHER], committer: "web-flow" },
    { parents: [HEAD, BASE, OTHER], committer: "web-flow" },
  ];
  for (const commit of cases) {
    const api = fakeApi({ prs: [pr()], heads: [OTHER], commit });
    const result = await go(api);
    assert.equal(result.outcome, "raced", JSON.stringify(commit));
    assert.equal(result.after, OTHER);
    assert.equal(result.expectedBase, BASE);
    assert.deepEqual(writes(api).map(([k]) => k), ["update"], JSON.stringify(commit));
  }
});

test("a dispatched CI run on a newer head is reported as raced, not as CI for the update", async () => {
  const api = fakeApi({
    prs: [pr()],
    runs: [[{ id: 5, headSha: HEAD }], [{ id: 5, headSha: HEAD }], [{ id: 8, headSha: OTHER, url: "u" }, { id: 5, headSha: HEAD }]],
  });
  const result = await go(api);
  assert.equal(result.outcome, "updated-ci-raced");
  assert.deepEqual(result.ci, { id: 8, headSha: OTHER, url: "u" });
});

test("a dispatched CI run that never appears fails the run", async () => {
  const api = fakeApi({ prs: [pr()], runs: [[]] });
  await assert.rejects(go(api), /no CI run appeared/);
});

test("a duplicate replay after the update finds nothing to do", async () => {
  const api = fakeApi({ prs: [pr({ mergeStateStatus: "CLEAN", headRefOid: MERGE, headStatuses: [] })] });
  assert.equal((await go(api)).outcome, "no-candidate");
  assert.deepEqual(writes(api), []);
});
