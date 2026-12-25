// What is happening now on one box of a component map, worked out from lists the
// app already loads. One pure function, so every rule has a table test. A false
// "stuck" costs more than a missed one: when a fact is unclear, say nothing.
import { deriveChecksStatus } from "../github/pull-request-status";
import { issueStatusCategory } from "../issues/status-category";
import type { AgentTask, GitHubPullRequest, InboxItem, Issue, IssuePullRequestSummary } from "../types";

const DAY_MS = 86_400_000;
export const REVIEW_STALE_MS = 2 * DAY_MS;
// A failed run posts its own comment just after it ends; that is not progress.
export const FAILURE_GRACE_MS = 60_000;

export type LiveState =
  | { kind: "you"; identifier: string }
  | { kind: "stuck"; reason: "blocked" | "run_failed"; identifier: string }
  | { kind: "stuck"; reason: "checks_failed"; identifier: string; number: number }
  | { kind: "stuck"; reason: "review_stale"; identifier: string; days: number }
  | { kind: "moving"; identifier: string }
  | { kind: "quiet"; open: number };

export interface LiveFacts {
  issues: ReadonlyMap<string, Issue>;
  inbox: readonly Pick<InboxItem, "issue_id" | "severity" | "archived">[];
  /** The agent task snapshot: active runs and each agent's last finished one. */
  tasks: readonly Pick<AgentTask, "issue_id" | "status" | "created_at" | "completed_at">[];
  /** Read only for the issues that `issuesToCheck` names. */
  pullRequests: ReadonlyMap<string, readonly GitHubPullRequest[]>;
  now: number;
}

type Task = LiveFacts["tasks"][number];

const ACTIVE = new Set<Task["status"]>(["queued", "dispatched", "running", "waiting_local_directory"]);
const isActive = (task: Task) => ACTIVE.has(task.status);
const isUnmerged = (pr: { state: string }) => pr.state === "open" || pr.state === "draft";

// Built-in categories only: a status the response did not resolve is neither.
function isOpen(issue: Issue) {
  const category = issueStatusCategory(issue);
  return category === "unstarted" || category === "started";
}

// `blocked` and `in_review` are built-in keys. Custom statuses carry only a
// lifecycle category, so their names are never guessed at.
function stuckOf(issue: Issue, tasks: readonly Task[], prs: readonly GitHubPullRequest[], now: number): LiveState | null {
  if (!isOpen(issue)) return null;
  const { identifier } = issue;
  if (issue.status === "blocked") return { kind: "stuck", reason: "blocked", identifier };
  if (tasks.some(isActive)) return null;

  const changed = Math.max(Date.parse(issue.updated_at), Date.parse(issue.last_activity_at ?? issue.updated_at));
  // A deferred task is a retry that is already scheduled.
  if (!tasks.some((task) => task.status === "deferred")) {
    const endOf = (task: Task) => Date.parse(task.completed_at ?? task.created_at);
    const last = [...tasks].sort((a, b) => endOf(b) - endOf(a))[0];
    // The snapshot holds an agent's last run, not the issue's. Anything that
    // happened on the issue after the failure means it may be old news.
    if (last?.status === "failed" && changed <= endOf(last) + FAILURE_GRACE_MS) {
      return { kind: "stuck", reason: "run_failed", identifier };
    }
  }

  if (issue.status !== "in_review") return null;
  const failed = prs.find((pr) => isUnmerged(pr) && !pr.snapshot_stale && deriveChecksStatus(pr).kind === "failed");
  if (failed) return { kind: "stuck", reason: "checks_failed", identifier, number: failed.number };
  if (now - changed >= REVIEW_STALE_MS) {
    return { kind: "stuck", reason: "review_stale", identifier, days: Math.floor((now - changed) / DAY_MS) };
  }
  return null;
}

/**
 * The state of a box from the issues it links. First match wins: you, stuck,
 * moving, quiet. Within one kind the first linked issue wins. Null for a box
 * with nothing to say.
 */
export function liveStateOf(issueIds: readonly string[], facts: LiveFacts): LiveState | null {
  const issues = [...new Set(issueIds)].flatMap((id) => facts.issues.get(id) ?? []);
  const tasksOf = (issue: Issue) => facts.tasks.filter((task) => task.issue_id === issue.id);

  const asks = issues.find(
    (issue) =>
      isOpen(issue) &&
      facts.inbox.some((item) => item.issue_id === issue.id && item.severity === "action_required" && !item.archived),
  );
  if (asks) return { kind: "you", identifier: asks.identifier };

  for (const issue of issues) {
    const stuck = stuckOf(issue, tasksOf(issue), facts.pullRequests.get(issue.id) ?? [], facts.now);
    if (stuck) return stuck;
  }

  const moving = issues.find((issue) => tasksOf(issue).some(isActive));
  if (moving) return { kind: "moving", identifier: moving.identifier };

  const open = issues.filter(isOpen).length;
  return open > 0 ? { kind: "quiet", open } : null;
}

/** The only issues whose pull requests are worth a request: in review, not merged. */
export function issuesToCheck(
  issues: readonly Issue[],
  summaries: Readonly<Record<string, readonly IssuePullRequestSummary[]>>,
): string[] {
  return issues
    .filter((issue) => issue.status === "in_review" && summaries[issue.id]?.some(isUnmerged))
    .map((issue) => issue.id);
}
