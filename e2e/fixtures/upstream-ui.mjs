// Shared synthetic payloads for both revisions. No live account or workspace is read.
const ws = "11111111-1111-4111-8111-111111111111";
const user = "22222222-2222-4222-8222-222222222222";
const issueId = "33333333-3333-4333-8333-333333333333";
const projectId = "44444444-4444-4444-8444-444444444444";
const resourceId = "55555555-5555-4555-8555-555555555555";
const at = "2026-12-30T08:00:00Z";
// Keep relative dates stable while browser timers continue to run.
export function setUpstreamUiClock(context) {
  return context.clock.setFixedTime(new Date("2027-01-01T09:00:00Z"));
}

const workspace = {
  id: ws, name: "Perf", slug: "perf",
  description: null, context: null,
  settings: { github_enabled: false }, repos: [],
  issue_prefix: "PERF", avatar_url: null,
  created_at: "2026-09-01T00:00:00Z", updated_at: "2026-09-01T00:00:00Z",
};

const me = {
  id: user, name: "Perf User", email: "perf@example.test", avatar_url: null,
  language: null, onboarded_at: "2026-09-01T00:00:00Z",
  onboarding_questionnaire: { source: "other" },
  created_at: "2026-09-01T00:00:00Z", updated_at: "2026-09-01T00:00:00Z",
};

const issue = {
  id: issueId, workspace_id: ws, number: 1,
  identifier: "PERF-1", title: "Typing under live runs",
  description: "Performance scenario fixture.", status: "in_progress",
  status_category: "in_progress", status_name: "In Progress", priority: "none",
  assignee_type: null, assignee_id: null, creator_type: "user", creator_id: user,
  parent_issue_id: null, project_id: null, position: 0,
  start_date: null, due_date: null, stage: null, metadata: {}, properties: {},
  labels: [], reactions: [],
  created_at: "2026-09-01T00:00:00Z", updated_at: "2026-09-01T00:00:00Z",
};

issue.title = "Review release notes";
issue.project_id = projectId;
issue.description = "Verify the release checklist before Friday.";
const project = {
  id: projectId, workspace_id: ws, title: "Launch checklist", description: "Prepare a small web release.",
  status: "in_progress", archived_at: null, creator_id: user, creator_type: "user",
  icon: null, lead_type: null, lead_id: null, issue_count: 1, resource_count: 1,
  access_mode: "workspace", priority: "none", created_at: at, updated_at: at,
};
const resource = {
  id: resourceId, project_id: projectId, kind: "github_repo", type: "github_repo",
  resource_type: "github_repo", resource_ref: { url: "https://github.com/acme-example/launch-kit" },
  created_at: at, updated_at: at,
};
const runtime = {
  id: "66666666-6666-4666-8666-666666666666", workspace_id: ws,
  daemon_id: "99999999-9999-4999-8999-999999999999",
  name: "Claude (Release workstation)", device_info: "Release workstation",
  metadata: { hostname: "Release workstation" }, provider: "claude", status: "online",
  runtime_mode: "local", owner_id: user, last_seen_at: at, created_at: at, updated_at: at,
};
const doc = {
  id: "77777777-7777-4777-8777-777777777777", workspace_id: ws, folder_id: null,
  title: "Release playbook", revision: 1, version_count: 1, updated_at: at,
  created_at: at, created_by_type: "member", created_by_id: user,
  updated_by_type: "member", updated_by_id: user,
};
const notice = {
  id: "88888888-8888-4888-8888-888888888888", workspace_id: ws, recipient_type: "member",
  recipient_id: user, type: "new_comment", severity: "normal", issue_id: issue.id,
  issue_identifier: issue.identifier, title: "Release review update", body: "The checklist is ready.",
  issue_status: issue.status, issue_title: issue.title, issue_project_id: project.id,
  read: false, archived: false, created_at: at,
};
const statuses = [["todo", "Todo"], ["in_progress", "In Progress"], ["done", "Done"]].map(
  ([key, name], position) => ({ id: key, workspace_id: ws, key, name, category: key,
    position, color: "#8290ab", created_at: at, updated_at: at }),
);
const responses = {
  "/api/projects": { projects: [project], total: 1 },
  [`/api/projects/${projectId}`]: project,
  [`/api/projects/${projectId}/resources`]: { resources: [resource] },
  [`/api/projects/${projectId}/activity`]: { entries: [], next_cursor: null },
  [`/api/projects/${projectId}/subscription`]: { subscribed: false },
  [`/api/projects/${projectId}/issues`]: { issues: [issue], total: 1 },
  "/api/issues": { issues: [issue], total: 1 },
  "/api/issues/table/rows": {
    query_fingerprint: "fixture", total: 1, branch_total: 1, rows: [{ issue }], next_cursor: null,
  },
  "/api/issues/table/facets": { query_fingerprint: "fixture", total: 1, facets: [] },
  "/api/issue-statuses": { statuses },
  "/api/issues/pull-requests": { pull_requests: [] },
  "/api/inbox": [notice],
  "/api/docs": { docs: [doc], folders: [] },
  [`/api/workspaces/${ws}/runtime-profiles`]: [],
  "/api/runtimes": [runtime],
  "/api/doc-folders": { folders: [], docs: [] },
};

export { user, workspace, projectId };

export function uiResponse(pathname, role) {
  if (Object.hasOwn(responses, pathname)) return responses[pathname];
  switch (pathname) {
    case "/api/config": return { feature_flags: {}, allow_signup: true };
    case "/api/me": return me;
    case "/api/workspaces": return [workspace];
    case "/api/client-usage": return {};
    case "/api/issue-view-preferences": return { prefs: { hidden: [], order: [] } };
    case "/api/issue-views": case "/api/agent-run-counts": case "/api/agent-activity-30d":
    case "/api/working-agents": case "/api/inbox/snoozed": case "/api/skills":
      return [];
    case "/api/autopilots": return { autopilots: [], total: 0 };
    case "/api/project-folders": return { folders: [], filed: [] };
    case "/api/notification-preferences": return { workspace_id: ws, preferences: {} };
    case "/api/issues/unread": return { items: [], next_cursor: null };
    case "/api/inbox/archived/page": return { items: [], next_cursor: null, has_more: false };
    case `/api/inbox/issues/${issueId}/read`: return { count: 0 };
    case "/api/agents": case "/api/runtimes": case "/api/squads":
    case "/api/agent-task-snapshot": case "/api/invitations": case "/api/inbox":
    case "/api/inbox/unread-summary": case "/api/pins": case "/api/chat/sessions":
      return [];
    case "/api/chat/pending-tasks/has-any": return { has_pending: false };
    case `/api/workspaces/${ws}/members`: return role ? [{
      id: user, user_id: user, workspace_id: ws, role, user: me,
      name: me.name, email: me.email, avatar_url: null, created_at: at, updated_at: at,
    }] : [];
    case "/api/projects/private": return { projects: [], total: 0 };
    case "/api/runtimes/mirror": return { state: "unavailable" };
    case "/api/projects": return { projects: [], total: 0 };
    case "/api/issues": return { issues: [], total: 0 };
    case "/api/issue-statuses": return { statuses: [] };
    case "/api/properties": return { properties: [], total: 0 };
    case "/api/quick-actions": return { quick_actions: [] };
    case "/api/assignee-frequency": return [];
    case "/api/labels": return { labels: [], total: 0 };
    case "/api/issue-workflows": return { workflows: [], total: 0 };
    case `/api/issues/${issueId}/duplicates`: return { duplicate_of: null, duplicates: [] };
    case `/api/issues/${issueId}/environments`:
      return { environments: [], configs: [], pending_starts: [], failed_starts: [] };
    // No live session: the description edits locally, as with no collab server.
    case `/api/issues/${issueId}/collab-ticket`: return { enabled: false };
    // Typing debounces a trigger preview. It is part of the cost being
    // measured, so it is answered rather than blocked.
    case `/api/issues/${issueId}/comments/trigger-preview`:
      return { agents: [], blocked: [] };
    case "/api/issues/child-progress": return { progress: [] };
    case `/api/issues/${issue.identifier}`:
    case `/api/issues/${issueId}`: return issue;
    case `/api/issues/${issueId}/timeline`: return [];
    case `/api/issues/${issueId}/task-runs`: return [];
    case `/api/issues/${issueId}/subscribers`:
    case `/api/issues/${issueId}/wakeups`:
    case `/api/issues/${issueId}/attachments`: return [];
    case `/api/issues/${issueId}/labels`: return { labels: [] };
    case `/api/issues/${issueId}/children`: return { issues: [] };
    case `/api/issues/${issueId}/pull-requests`: return { pull_requests: [] };
    default: return undefined;
  }
}
