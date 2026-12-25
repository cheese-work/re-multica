// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { GitHubPullRequest, Issue } from "../types";
import { issuesToCheck, liveStateOf, type LiveFacts, type LiveState } from "./component-map-live";

const NOW = Date.parse("2026-03-10T12:00:00Z");
const ago = (hours: number) => new Date(NOW - hours * 3_600_000).toISOString();

const issue = (id: string, patch: Partial<Issue> = {}) =>
  ({ id, identifier: id.toUpperCase(), status: "in_progress", status_category: "started", updated_at: ago(1), ...patch }) as Issue;
const review = (id: string, hours: number) => issue(id, { status: "in_review", updated_at: ago(hours) });
const task = (issueId: string, status: LiveFacts["tasks"][number]["status"], hours = 1) => ({
  issue_id: issueId,
  status,
  created_at: ago(hours),
  completed_at: status === "completed" || status === "failed" ? ago(hours) : null,
});
const ask = (issueId: string, patch: Partial<LiveFacts["inbox"][number]> = {}) => ({
  issue_id: issueId,
  severity: "action_required" as const,
  archived: false,
  ...patch,
});
const pr = (patch: Partial<GitHubPullRequest> = {}) =>
  ({ number: 91, state: "open", checks_rollup: "failure", ...patch }) as GitHubPullRequest;

interface Given {
  issues: Issue[];
  inbox?: LiveFacts["inbox"];
  tasks?: LiveFacts["tasks"];
  prs?: Record<string, GitHubPullRequest[]>;
}

function stateOf({ issues, inbox = [], tasks = [], prs = {} }: Given, ids = issues.map((i) => i.id)) {
  return liveStateOf(ids, {
    issues: new Map(issues.map((i) => [i.id, i])),
    inbox,
    tasks,
    pullRequests: new Map(Object.entries(prs)),
    now: NOW,
  });
}

const quiet = (open: number): LiveState => ({ kind: "quiet", open });
const stuck = (reason: "blocked" | "run_failed", identifier: string): LiveState => ({ kind: "stuck", reason, identifier });

describe("liveStateOf", () => {
  const cases: [string, Given, LiveState | null][] = [
    ["you: an open action on a linked issue", { issues: [issue("a-1")], inbox: [ask("a-1")] }, { kind: "you", identifier: "A-1" }],
    ["not you: the item is archived", { issues: [issue("a-1")], inbox: [ask("a-1", { archived: true })] }, quiet(1)],
    ["not you: only attention", { issues: [issue("a-1")], inbox: [ask("a-1", { severity: "attention" })] }, quiet(1)],
    ["not you: another issue", { issues: [issue("a-1")], inbox: [ask("a-9")] }, quiet(1)],
    ["not you: the issue is done", { issues: [issue("a-1", { status: "done", status_category: "done" })], inbox: [ask("a-1")] }, null],

    ["stuck: blocked", { issues: [issue("a-1", { status: "blocked" })] }, stuck("blocked", "A-1")],
    ["stuck: blocked even with a run", { issues: [issue("a-1", { status: "blocked" })], tasks: [task("a-1", "running")] }, stuck("blocked", "A-1")],
    ["not stuck: a custom status named like blocked", { issues: [issue("a-1", { status: "blocked_by_legal" })] }, quiet(1)],

    ["stuck: the last run failed", { issues: [issue("a-1", { updated_at: ago(2) })], tasks: [task("a-1", "failed", 2)] }, stuck("run_failed", "A-1")],
    [
      "stuck: the failure comment lands just after the run",
      { issues: [issue("a-1", { updated_at: ago(3), last_activity_at: ago(2 - 30 / 3600) })], tasks: [task("a-1", "failed", 2)] },
      stuck("run_failed", "A-1"),
    ],
    ["not stuck: activity after the failure", { issues: [issue("a-1", { updated_at: ago(1) })], tasks: [task("a-1", "failed", 2)] }, quiet(1)],
    [
      "not stuck: a later run completed",
      { issues: [issue("a-1", { updated_at: ago(5) })], tasks: [task("a-1", "failed", 5), task("a-1", "completed", 4)] },
      quiet(1),
    ],
    [
      "not stuck: a retry is running",
      { issues: [issue("a-1", { updated_at: ago(2) })], tasks: [task("a-1", "failed", 2), task("a-1", "running")] },
      { kind: "moving", identifier: "A-1" },
    ],
    [
      "not stuck: a retry is scheduled",
      { issues: [issue("a-1", { updated_at: ago(2) })], tasks: [task("a-1", "failed", 2), task("a-1", "deferred")] },
      quiet(1),
    ],
    [
      "not stuck: the failed run's issue is cancelled",
      { issues: [issue("a-1", { status: "cancelled", status_category: "closed", updated_at: ago(2) })], tasks: [task("a-1", "failed", 2)] },
      null,
    ],

    ["stuck: in review for two days", { issues: [review("a-1", 48)] }, { kind: "stuck", reason: "review_stale", identifier: "A-1", days: 2 }],
    ["not stuck: in review for 47 hours", { issues: [review("a-1", 47)] }, quiet(1)],
    ["not stuck: an old review with a fresh comment", { issues: [issue("a-1", { status: "in_review", updated_at: ago(90), last_activity_at: ago(1) })] }, quiet(1)],
    ["not stuck: an old review with a run on it", { issues: [review("a-1", 90)], tasks: [task("a-1", "queued")] }, { kind: "moving", identifier: "A-1" }],
    ["not stuck: an old issue that is not in review", { issues: [issue("a-1", { updated_at: ago(900) })] }, quiet(1)],
    ["not stuck: no readable date", { issues: [issue("a-1", { status: "in_review", updated_at: "" })] }, quiet(1)],

    ["stuck: checks failed in review", { issues: [review("a-1", 1)], prs: { "a-1": [pr()] } }, { kind: "stuck", reason: "checks_failed", identifier: "A-1", number: 91 }],
    ["not stuck: the failed PR is merged", { issues: [review("a-1", 1)], prs: { "a-1": [pr({ state: "merged" })] } }, quiet(1)],
    ["not stuck: the check snapshot is stale", { issues: [review("a-1", 1)], prs: { "a-1": [pr({ snapshot_stale: true })] } }, quiet(1)],
    ["not stuck: checks still run", { issues: [review("a-1", 1)], prs: { "a-1": [pr({ checks_rollup: "pending" })] } }, quiet(1)],
    ["not stuck: failed checks outside review", { issues: [issue("a-1")], prs: { "a-1": [pr()] } }, quiet(1)],

    ["moving: an active run", { issues: [issue("a-1")], tasks: [task("a-1", "dispatched")] }, { kind: "moving", identifier: "A-1" }],
    ["not moving: a run on another issue", { issues: [issue("a-1")], tasks: [task("a-9", "running")] }, quiet(1)],

    ["quiet: counts open issues only", { issues: [issue("a-1"), issue("a-2", { status: "done", status_category: "done" }), issue("a-3")] }, quiet(2)],
    ["nothing: no open issue", { issues: [issue("a-1", { status: "done", status_category: "done" })] }, null],
    ["nothing: no linked issue", { issues: [] }, null],

    [
      "tie: you beats stuck on an earlier link",
      { issues: [issue("a-1", { status: "blocked" }), issue("a-2")], inbox: [ask("a-2")] },
      { kind: "you", identifier: "A-2" },
    ],
    [
      "tie: stuck beats moving on an earlier link",
      { issues: [issue("a-1"), issue("a-2", { status: "blocked" })], tasks: [task("a-1", "running")] },
      stuck("blocked", "A-2"),
    ],
    [
      "tie: moving beats quiet on an earlier link",
      { issues: [issue("a-1"), issue("a-2")], tasks: [task("a-2", "running")] },
      { kind: "moving", identifier: "A-2" },
    ],
    [
      "tie: two stuck issues, the first link wins",
      { issues: [review("a-1", 72), issue("a-2", { status: "blocked" })] },
      { kind: "stuck", reason: "review_stale", identifier: "A-1", days: 3 },
    ],
  ];

  it.each(cases)("%s", (_name, given, expected) => {
    expect(stateOf(given)).toEqual(expected);
  });

  it("counts an issue linked twice once, and skips one the list did not return", () => {
    expect(stateOf({ issues: [issue("a-1")] }, ["a-1", "a-1", "gone"])).toEqual(quiet(1));
  });
});

describe("issuesToCheck", () => {
  it("names only issues in review with an unmerged pull request", () => {
    const summaries = Object.fromEntries(
      ([["a-1", "open"], ["a-2", "draft"], ["a-3", "merged"], ["a-4", "open"]] as const).map(([id, state]) => [
        id,
        [{ state } as never],
      ]),
    );
    const issues = [review("a-1", 1), review("a-2", 1), review("a-3", 1), issue("a-4"), review("a-5", 1)];
    expect(issuesToCheck(issues, summaries)).toEqual(["a-1", "a-2"]);
  });
});
