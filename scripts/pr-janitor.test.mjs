import assert from "node:assert/strict";
import { test } from "node:test";

import { evaluate, run } from "./pr-janitor.mjs";

const policy = {
  owner: "cheese-work",
  baseBranch: "main",
  agentLogins: ["re-cheese-dev"],
  headPrefix: "agent/",
};

// A same-repo agent PR GitHub reports as BEHIND + MERGEABLE.
function pr(overrides = {}) {
  return {
    number: 9,
    isDraft: false,
    isCrossRepository: false,
    headRepositoryOwner: { login: "cheese-work" },
    author: { __typename: "Bot", login: "re-cheese-dev" },
    baseRefName: "main",
    headRefName: "agent/devpool/abc",
    headRefOid: "1111111111111111111111111111111111111111",
    mergeStateStatus: "BEHIND",
    mergeable: "MERGEABLE",
    labels: { nodes: [] },
    ...overrides,
  };
}

// Records every GitHub call; scripted responses stand in for the REST API.
function fakeApi({ prs, update = { status: 202 }, heads = [] } = {}) {
  const calls = [];
  const queue = [...heads];
  return {
    calls,
    async listOpenPulls() {
      calls.push(["list"]);
      return prs;
    },
    async updateBranch(number, expectedHeadSha) {
      calls.push(["update", number, expectedHeadSha]);
      return update;
    },
    async headSha(number) {
      calls.push(["head", number]);
      return queue.length ? queue.shift() : null;
    },
    async dispatchCi(ref) {
      calls.push(["dispatch", ref]);
    },
  };
}

const quiet = { log() {}, sleep: async () => {} };
const writes = (api) => api.calls.filter(([k]) => k === "update" || k === "dispatch");

test("an eligible BEHIND + MERGEABLE agent PR is eligible", () => {
  assert.deepEqual(evaluate(pr(), policy), { eligible: true, reason: "behind-mergeable" });
});

test("re-multica #5 replay: CLEAN despite drift is skipped, commit distance is never used", () => {
  const five = pr({
    number: 5,
    headRefName: "agent/devpool/5a072d779cab",
    headRefOid: "966c6562850e59d5252b5eab6dbda3397f966c0e",
    mergeStateStatus: "CLEAN",
    behindBy: 10,
  });
  assert.deepEqual(evaluate(five, policy), { eligible: false, reason: "state-CLEAN" });
});

test("ineligible PRs fail closed with a named reason", () => {
  const cases = [
    [{ isCrossRepository: true }, "fork"],
    [{ headRepositoryOwner: { login: "someone" } }, "fork"],
    [{ headRepositoryOwner: null }, "fork"],
    [{ author: { __typename: "User", login: "re-cheese-dev" } }, "not-agent"],
    [{ author: { __typename: "Bot", login: "dependabot" } }, "not-agent"],
    [{ author: null }, "not-agent"],
    [{ headRefName: "feature/x" }, "not-agent-branch"],
    [{ baseRefName: "release" }, "base-release"],
    [{ isDraft: true }, "draft"],
    [{ mergeStateStatus: "DIRTY", mergeable: "CONFLICTING" }, "state-DIRTY"],
    [{ mergeStateStatus: "BEHIND", mergeable: "CONFLICTING" }, "mergeable-CONFLICTING"],
    [{ mergeStateStatus: "BEHIND", mergeable: "UNKNOWN" }, "mergeable-UNKNOWN"],
    [{ mergeStateStatus: "UNKNOWN" }, "state-UNKNOWN"],
    [{ mergeStateStatus: undefined }, "state-undefined"],
    [{ labels: { nodes: [{ name: "hold" }] } }, "label-hold"],
    [{ labels: { nodes: [{ name: "Human-Hold" }] } }, "label-human-hold"],
    [{ labels: { nodes: [{ name: "janitor:skip" }] } }, "label-janitor:skip"],
    [{ labels: { nodes: [{ name: "tier-2" }] } }, "tier-2-no-opt-in"],
    [{ labels: { nodes: [{ name: "tier-2" }, { name: "hold" }, { name: "janitor:allow" }] } }, "label-hold"],
    [{ labels: null }, "labels-unknown"],
    [{ headRefOid: "" }, "head-unknown"],
  ];
  for (const [overrides, reason] of cases) {
    assert.deepEqual(evaluate(pr(overrides), policy), { eligible: false, reason }, reason);
  }
});

test("a Tier 2 PR is eligible only with the explicit opt-in label", () => {
  const optedIn = pr({ labels: { nodes: [{ name: "tier-2" }, { name: "janitor:allow" }] } });
  assert.equal(evaluate(optedIn, policy).eligible, true);
});

test("one update per run against the scanned head, then CI on the new head", async () => {
  const api = fakeApi({
    prs: [pr({ number: 12 }), pr({ number: 10 }), pr({ number: 11, mergeStateStatus: "CLEAN" })],
    heads: ["1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"],
  });
  const result = await run({ api, policy, dryRun: false, ...quiet });
  assert.deepEqual(writes(api), [
    ["update", 10, "1111111111111111111111111111111111111111"],
    ["dispatch", "agent/devpool/abc"],
  ]);
  assert.equal(result.outcome, "updated");
  assert.equal(result.number, 10);
  assert.equal(result.before, "1111111111111111111111111111111111111111");
  assert.equal(result.after, "2222222222222222222222222222222222222222");
});

test("dry run and an empty scan write nothing", async () => {
  const dry = fakeApi({ prs: [pr()] });
  assert.equal((await run({ api: dry, policy, dryRun: true, ...quiet })).outcome, "dry-run");
  assert.deepEqual(writes(dry), []);

  const none = fakeApi({ prs: [pr({ mergeStateStatus: "CLEAN" }), pr({ isCrossRepository: true })] });
  assert.equal((await run({ api: none, policy, dryRun: false, ...quiet })).outcome, "no-candidate");
  assert.deepEqual(writes(none), []);
});

test("a stale head SHA is skipped without CI or retry", async () => {
  const api = fakeApi({
    prs: [pr()],
    update: { status: 422, message: "expected head sha didn't match current head ref." },
  });
  const result = await run({ api, policy, dryRun: false, ...quiet });
  assert.equal(result.outcome, "skipped-stale-head");
  assert.deepEqual(writes(api), [["update", 9, "1111111111111111111111111111111111111111"]]);
});

test("a conflict found during update leaves the PR to the RC-100 conflict path", async () => {
  const api = fakeApi({ prs: [pr()], update: { status: 422, message: "merge conflict between base and head" } });
  const result = await run({ api, policy, dryRun: false, ...quiet });
  assert.equal(result.outcome, "skipped-conflict");
  assert.deepEqual(writes(api).map(([k]) => k), ["update"]);
});

test("a PR already refreshed by someone else is skipped", async () => {
  const api = fakeApi({ prs: [pr()], update: { status: 422, message: "There are no new commits on the base branch." } });
  assert.equal((await run({ api, policy, dryRun: false, ...quiet })).outcome, "skipped-up-to-date");
  assert.deepEqual(writes(api).map(([k]) => k), ["update"]);
});

test("any other refusal fails the run loudly and dispatches nothing", async () => {
  const api = fakeApi({ prs: [pr()], update: { status: 403, message: "Resource not accessible by integration" } });
  await assert.rejects(run({ api, policy, dryRun: false, ...quiet }), /403 Resource not accessible/);
  assert.deepEqual(writes(api).map(([k]) => k), ["update"]);
});

test("an accepted update whose head never moves does not dispatch CI on the old head", async () => {
  const same = "1111111111111111111111111111111111111111";
  const api = fakeApi({ prs: [pr()], heads: Array(20).fill(same) });
  await assert.rejects(run({ api, policy, dryRun: false, ...quiet }), /head did not move/);
  assert.deepEqual(writes(api).map(([k]) => k), ["update"]);
});

test("a duplicate replay after the update finds nothing to do", async () => {
  // GitHub reports the refreshed PR as CLEAN on the next scan.
  const api = fakeApi({ prs: [pr({ mergeStateStatus: "CLEAN", headRefOid: "2".repeat(40) })] });
  const result = await run({ api, policy, dryRun: false, ...quiet });
  assert.equal(result.outcome, "no-candidate");
  assert.deepEqual(writes(api), []);
});
