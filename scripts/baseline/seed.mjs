// Fills an empty throwaway stack with made-up data shaped like a busy workspace.
// Usage: BASE=http://localhost:18454 DATABASE_URL=... node scripts/baseline/seed.mjs <out.json>
// The stack must run with MULTICA_DEV_VERIFICATION_CODE=000000. Never point this at a real database.
import pg from "pg";
import { writeFileSync } from "node:fs";

const BASE = process.env.BASE;
const db = new pg.Client(process.env.DATABASE_URL);
await db.connect();
if ((await db.query("SELECT count(*)::int AS n FROM workspace")).rows[0].n) {
  throw new Error("database is not empty: seed only a fresh throwaway stack");
}

let token = "";
let slug = "";
async function api(method, path, body) {
  const res = await fetch(BASE + path, {
    method,
    headers: {
      "Content-Type": "application/json",
      ...(token && { Authorization: `Bearer ${token}` }),
      ...(slug && { "X-Workspace-Slug": slug }),
    },
    body: body && JSON.stringify(body),
  });
  const text = await res.text();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${text.slice(0, 200)}`);
  return text ? JSON.parse(text) : null;
}
const one = async (sql, args) => (await db.query(sql, args)).rows[0];

const email = "alex@example.com";
await api("POST", "/auth/send-code", { email });
token = (await api("POST", "/auth/verify-code", { email, code: "000000" })).token;
await api("PATCH", "/api/me", { name: "Alex Morgan" });
const user = await one('SELECT id FROM "user" WHERE email=$1', [email]);
await db.query(
  `UPDATE "user" SET onboarded_at=now(), onboarding_questionnaire='{"source":["friends_colleagues"],"source_other":null,"source_skipped":false}' WHERE id=$1`,
  [user.id],
);
const ws = await api("POST", "/api/workspaces", { name: "Northwind", slug: "northwind" });
slug = ws.slug;
await db.query("UPDATE workspace SET issue_prefix='NW' WHERE id=$1", [ws.id]);

const projects = [];
for (const title of ["Tidepool Launch", "harbor-web", "harbor-pocket", "Signup Funnel", "Invoicing", "Crash Triage", "Lobby Display", "Restore Drills", "Docs Site", "keyring-lib", "Catalog Sync"]) {
  projects.push(await api("POST", "/api/projects", { title }));
}

const property = (name, type, options) => api("POST", "/api/properties", { name, type, ...(options && { config: { options } }) });
const area = await property("Area", "select", [{ name: "Backend", color: "#3b82f6" }, { name: "Web", color: "#22c55e" }]);
const effort = await property("Estimate (days)", "number");
const check = await property("Evidence", "text");

const runtime = await one(
  `INSERT INTO agent_runtime (workspace_id,name,runtime_mode,provider,status,device_info,metadata,owner_id)
   VALUES ($1,'build-box-01','local','claude','online','Linux x86_64','{}',$2) RETURNING id`,
  [ws.id, user.id],
);
const agents = {};
for (const name of ["Planner", "Builder", "Reviewer"]) {
  agents[name] = (
    await one(
      `INSERT INTO agent (workspace_id,name,description,instructions,runtime_mode,runtime_config,runtime_id,visibility,permission_mode,max_concurrent_tasks,owner_id,status)
       VALUES ($1,$2,'Sample agent','','local','{}',$3,'workspace','public_to',3,$4,'idle') RETURNING id`,
      [ws.id, name, runtime.id, user.id],
    )
  ).id;
}

const issue = (title, extra = {}) => api("POST", "/api/issues", { title, ...extra });
const others = [];
for (const [title, status] of [
  ["Add a dry run to the warehouse import", "in_progress"],
  ["Send the weekly digest on Mondays", "in_review"],
  ["Map tiles fail to load behind the proxy", "blocked"],
  ["Rotate the signing key without downtime", "in_progress"],
  ["Cut image size of the render worker", "in_progress"],
  ["Keep a draft order after a reload", "todo"],
  ["Offer CSV export on the report page", "backlog"],
]) others.push(await issue(title, { status, priority: "medium", project_id: projects[1].id }));

const main = await issue("Ship a preview environment for every pull request, with seeded data and automatic teardown", {
  status: "in_progress",
  priority: "high",
  project_id: projects[0].id,
  description: `## Request

> Give every pull request its own preview, so a reviewer can click through the change before merge.

## Outcome

Opening a pull request creates a preview within ten minutes. Closing it removes the preview and its database. The issue shows the link and the last check.

## Acceptance

- [x] Preview URL is posted on the issue
- [x] Seed data is loaded with \`make seed\`
- [ ] Teardown runs when the pull request closes
- [ ] A failed build leaves the previous preview in place

## Limits

- No production data in a preview.
- At most five previews at a time.

See the [runbook](https://example.com/runbook).`,
});
await api("PUT", `/api/issues/${main.id}/properties/${area.id}`, { value: area.config.options[1].id });
await api("PUT", `/api/issues/${main.id}/properties/${effort.id}`, { value: 3 });
await api("PUT", `/api/issues/${main.id}/properties/${check.id}`, { value: "CI run 4821 green" });
await db.query("UPDATE issue SET assignee_type='agent', assignee_id=$2, start_date=now()-interval '2 days', due_date=now()+interval '5 days' WHERE id=$1", [main.id, agents.Builder]);
for (const title of ["Seed script for preview databases", "Teardown job on pull request close"]) {
  await issue(title, { parent_issue_id: main.id, status: title.startsWith("Seed") ? "done" : "todo" });
}

// A comment history: people through the API, agents straight into the table.
let age = 300;
const stamp = async (id) => db.query("UPDATE comment SET created_at=now()-make_interval(mins=>$2), updated_at=now()-make_interval(mins=>$2) WHERE id=$1", [id, (age -= 22)]);
async function human(content, parent) {
  const c = await api("POST", `/api/issues/${main.id}/comments`, { content, ...(parent && { parent_id: parent }) });
  await stamp(c.id);
  return c.id;
}
async function agent(name, content, parent) {
  const c = await one(
    `INSERT INTO comment (issue_id,workspace_id,author_type,author_id,content,type,parent_id) VALUES ($1,$2,'agent',$3,$4,'comment',$5) RETURNING id`,
    [main.id, ws.id, agents[name], content, parent || null],
  );
  await stamp(c.id);
  return c.id;
}
const first = await human("Please start with the smallest version: one preview per pull request, no custom domains.");
await agent("Planner", "Plan:\n\n1. Build the image from the pull request head.\n2. Start it with a fresh database and `make seed`.\n3. Post the link here and remove it on close.\n\nI will hand step 1 to Builder.", first);
await human("Looks right. Keep the teardown in the same change.", first);
const built = await agent("Builder", "Preview for the current head is up: <https://example.com/preview/214>.\n\n| Check | Result |\n| --- | --- |\n| Build | passed in 6m 12s |\n| Seed | 40 rows |\n| Health | 200 |");
await agent("Reviewer", "Reviewed the head: **PASS**, one note.\n\n```bash\nmake preview PR=214   # recreates the same preview\n```\n\nThe teardown job needs a timeout.", built);
await human("Timeout added in the next push. Thank you both.", built);

const task = await one(
  `INSERT INTO agent_task_queue (agent_id,runtime_id,issue_id,status,result,started_at,completed_at,created_at)
   VALUES ($1,$2,$3,'completed',$4,now()-interval '48 minutes',now()-interval '31 minutes',now()-interval '49 minutes') RETURNING id`,
  [agents.Builder, runtime.id, main.id, JSON.stringify({ comment: "Teardown job added and tested.", output: "Teardown job added and tested.", session_id: "sample" })],
);
for (const [i, [type, tool, content]] of [
  ["text", null, "Reading the workflow that builds the preview."],
  ["tool_use", "Read", null],
  ["tool_use", "Bash", null],
  ["text", null, "Teardown job added and tested."],
].entries()) {
  await db.query("INSERT INTO task_message (task_id,seq,type,tool,content) VALUES ($1,$2,$3,$4,$5)", [task.id, i + 1, type, tool, content]);
}

// Sidebar: saved views, inbox and chats.
for (const name of ["Unsorted", "Waiting on review", "Due this week", "Needs an estimate", "Verify after release", "Running now", "Big themes", "Someday"]) {
  await api("POST", "/api/issue-views", { name, scope_type: "workspace", visibility: "workspace", definition_version: 1, query: {}, display: {} }).catch((e) => console.warn(e.message));
}
for (const [i, other] of others.entries()) {
  await db.query(
    `INSERT INTO inbox_item (workspace_id,recipient_type,recipient_id,type,issue_id,title,created_at) VALUES ($1,'member',$2,'new_comment',$3,$4,now()-make_interval(mins=>$5))`,
    [ws.id, user.id, other.id, other.title, 10 + i * 7],
  );
}
for (const title of ["Preview quota", "Import dry run"]) {
  await api("POST", "/api/chat/sessions", { agent_id: agents.Planner, title }).catch((e) => console.warn(e.message));
}

// Creating comments on an assigned issue queues runs that no daemon will ever take.
await db.query("DELETE FROM agent_task_queue WHERE status<>'completed'");
// History reads in order: the issue is older than its comments.
await db.query("UPDATE issue SET created_at=now()-interval '6 hours' WHERE id=$1", [main.id]);
await db.query("UPDATE activity_log SET created_at=now()-interval '5 hours 50 minutes' WHERE issue_id=$1", [main.id]);
await db.query("UPDATE chat_session SET unread_since=now() WHERE workspace_id=$1", [ws.id]);

writeFileSync(process.argv[2], JSON.stringify({ token, path: `/${slug}/issues/${main.identifier}` }));
await db.end();
console.log("seeded", main.identifier);
