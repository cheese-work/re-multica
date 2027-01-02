#!/usr/bin/env node
// Gates and runs .github/workflows/cd-deploy.yml: `migrations <base>`, `authorize`, `plan`, `find`, `admit <record>`, `cutover` and `verify`.
// Installation names (repository, owners, actors) come from repository variables. Host commands,
// paths and the health URL come from a private host config file (KEY=VALUE lines), never from code.
import { spawnSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { appendFileSync, existsSync, mkdirSync, readFileSync, realpathSync, renameSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { GateError, verify } from "./cd-qualify.mjs";
import { latestGreenMain } from "./ci-scope.mjs";

const SHA = /^[0-9a-f]{40}$/;
const QUALIFY = ".github/workflows/cd-qualification.yml";
const DEPLOY = ".github/workflows/cd-deploy.yml";
const SLOT_EVENTS = ["schedule", "workflow_run"];
// What the Dockerfiles copy into the server and web images, without tests. git pathspecs.
export const IMAGE_INPUTS = ["Dockerfile", "Dockerfile.web", ".dockerignore", "LICENSE", "NOTICE", "docker/entrypoint.sh", "docker/daemon-mirror.sh", "server",
  "package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "turbo.json", ".npmrc", "patches", "apps/mobile/patches", "apps/web", "packages",
  ":(exclude,glob)**/*_test.go", ":(exclude,glob)**/*.test.ts", ":(exclude,glob)**/*.test.tsx"];
const list = (v) => (v ?? "").split(",").map((s) => s.trim()).filter(Boolean);
const fail = (errors) => { if (errors.length) throw new GateError(errors.join("\n")); };

// Decides whether a commit may deploy. A slot deploys its candidate (SLOT_SHA) only when an owner or configured merger
// merged it; otherwise it stops with a notice, and an allowed actor's rerun approves it. Manual runs
// and every rerun need a listed owner or actor.
export function authorize(env, mergedBy = "") {
  const errors = [];
  const repo = env.GITHUB_REPOSITORY ?? "";
  if (!env.TRUSTED_REPOSITORY) errors.push("deployment is off: TRUSTED_REPOSITORY is not configured");
  else if (env.TRUSTED_REPOSITORY !== repo) errors.push(`untrusted repository ${repo}`);
  if (env.GITHUB_REF !== "refs/heads/main") errors.push(`untrusted ref ${env.GITHUB_REF}: only refs/heads/main deploys`);
  else if (env.GITHUB_REF_PROTECTED !== "true") errors.push("main is not protected by a branch rule or ruleset");
  const owners = list(env.DEPLOY_OWNERS);
  const allowed = [...owners, ...list(env.DEPLOY_ACTORS)];
  if (!owners.length) errors.push("no owner is configured: DEPLOY_OWNERS is empty");
  const trigger = env.GITHUB_TRIGGERING_ACTOR || env.GITHUB_ACTOR;
  const attempt = env.GITHUB_RUN_ATTEMPT ?? "";
  if (!/^[1-9][0-9]*$/.test(attempt)) errors.push(`unknown run attempt ${attempt}`);
  let sha = "";
  let notice = "";
  if (SLOT_EVENTS.includes(env.GITHUB_EVENT_NAME)) {
    sha = env.SLOT_SHA ?? "";
    if (env.SCHEDULE !== "on") errors.push("the schedule is off: CD_SCHEDULE is not on");
    if (attempt !== "1" && !allowed.includes(trigger)) errors.push(`actor ${trigger} may not rerun a deployment`);
    if (attempt === "1" && ![...owners, ...list(env.DEPLOY_MERGERS)].includes(mergedBy)) notice = `${sha} was merged by ${mergedBy || "no pull request"}, not an owner. To deploy it, an allowed actor runs: gh run rerun ${env.GITHUB_RUN_ID} -R ${repo}`;
  } else if (env.GITHUB_EVENT_NAME === "workflow_dispatch") {
    sha = env.DISPATCH_SHA ?? "";
    const workflowSha = env.WORKFLOW_SHA ?? "";
    if (!workflowSha && env.ADOPT === "true") errors.push("workflow_sha is required with adopt");
    if (workflowSha && !SHA.test(workflowSha)) errors.push("workflow_sha must be a full lowercase commit SHA");
    else if (workflowSha && workflowSha !== env.GITHUB_SHA) errors.push(`workflow_sha ${workflowSha} does not match GITHUB_SHA ${env.GITHUB_SHA}`);
    for (const who of new Set([env.GITHUB_ACTOR, trigger])) if (!allowed.includes(who)) errors.push(`actor ${who} may not start or rerun a deployment`);
  } else {
    errors.push(`untrusted event ${env.GITHUB_EVENT_NAME}`);
  }
  if (!SHA.test(sha)) errors.push(`candidate ${sha || "(empty)"} is not a full lowercase commit SHA`);
  fail(errors);
  return { sha, deploy: notice ? "false" : "true", notice };
}

// Only a single, explicit old FK declaration proves a constraint drop safe.
function knownForeignKeys(history) {
  const foreignKeys = new Set();
  for (const match of history.matchAll(/(?:^|;)\s*ALTER TABLE\s+([a-z_][a-z_0-9]*(?:\.[a-z_][a-z_0-9]*)?)\s+ADD CONSTRAINT\s+([a-z_][a-z_0-9]*)\s+FOREIGN KEY\b/gi)) {
    const occurrences = history.match(new RegExp("\\bconstraint\\s+" + match[2] + "\\b", "gi")) ?? [];
    if (occurrences.length === 1) foreignKeys.add((match[1] + "." + match[2]).toLowerCase());
  }
  return foreignKeys;
}

// The marker is a review attestation, not an SQL safety inference.
function reviewedSQL(sql) {
  if (!/^-- old-version-safe:[^\S\r\n]*\S[^\r\n]*$/.test(sql.split(/\r?\n/, 1)[0])) return false;
  const tokens = sql.match(/--[^\r\n]*|\/\*[^]*?\*\/|'(?:''|[^'\\])*'|"(?:""|[^"\\])*"|(\$(?:[a-z_][a-z_0-9]*)?\$)[^]*?\1|[a-z_][a-z_0-9$]*|[^]/gi) ?? [];
  let clean = "";
  for (const t of tokens) {
    if (t.startsWith("/*")) { if (t.slice(2, -2).includes("/*")) return false; clean += " "; }
    else if (t.startsWith("--")) clean += " ";
    else if (t.startsWith("$")) {
      if (!/^\s*create\s+(?:or\s+replace\s+)?function\b/i.test(clean.split(";").at(-1))) return false;
      clean += " literal ";
    } else if (t.startsWith("'") || t.startsWith('"')) {
      if (t.length < 2 || t.at(-1) !== t[0]) return false;
      clean += " identifier ";
    } else if (t === "\\" || t === "&") return false;
    else clean += t.toLowerCase();
  }
  clean = clean.replace(/\s+/g, " ");
  if (/(?:^|;)\s*do\b/.test(clean)) return false;
  return !/\b(?:drop\s+(?:table|column)|truncate|rename)\b|\balter\s+(?:column\s+)?\w+\s+(?:set\s+data\s+)?type\b|\balter\s+table\b[^;]*\bdrop\s+(?!(?:constraint|default|not null)\b)/i.test(clean);
}

// String literals have already been masked. Consume complete expressions so an
// identifier followed by "(" cannot smuggle a call into an otherwise safe list.
function simplePredicate(text) {
  const tokens = text.match(/[a-z_][a-z_0-9]*|\d+(?:\.\d+)?|<>|!=|<=|>=|\S/g) ?? [];
  let pos = 0;
  const take = token => {
    if (tokens[pos] !== token) return false;
    pos++;
    return true;
  };
  function value() {
    const sign = take("+") || take("-");
    const token = tokens[pos++];
    if (!token) return false;
    if (/^\d/.test(token)) return true;
    if (sign || !/^[a-z_]/.test(token)) return false;
    return !/^(and|or|not|is|in|select|exists|case|current_date|current_time|current_timestamp|current_user|current_role|current_catalog|current_schema|localtime|localtimestamp|session_user|user|default)$/.test(token);
  }
  function term(depth) {
    while (take("not")) {} // Unary NOT
    if (take("(")) return depth < 64 && expression(depth + 1) && take(")");
    if (!value()) return false;
    if (take("is")) {
      take("not");
      return take("null");
    }
    if (["=", "<>", "!=", "<", ">", "<=", ">="].some(take)) return value();
    const negated = take("not");
    if (!take("in")) return !negated;
    if (!take("(") || !value()) return false;
    while (take(",")) if (!value()) return false;
    return take(")");
  }
  function expression(depth) {
    if (!term(depth)) return false;
    while (take("and") || take("or")) if (!term(depth)) return false;
    return true;
  }
  return expression(0) && pos === tokens.length;
}

// Small fail-closed SQL allowlist. Unsupported syntax requires an allowed actor.
export function additiveSQL(sql, foreignKeys = new Set(), createdTables = new Set()) {
  if (reviewedSQL(sql)) return true;
  const tokens = sql.match(/--[^\r\n]*(?:[\r\n]|$)|\/\*[^]*?\*\/|'(?:''|[^'\\])*'|"(?:""|[^"\\])*"|[a-z_][a-z_0-9]*|\d+(?:\.\d+)?|[(),;.\[\]+-]|\s+|[^]/gi) ?? [];
  let clean = "";
  for (const t of tokens) {
    if (t.startsWith("/*")) { if (t.slice(2, -2).includes("/*")) return false; clean += " "; continue; }
    if (t.startsWith("--")) { clean += " "; continue; }
    if (t.startsWith("'")) {
      if (t.length < 2 || !t.endsWith("'")) return false;
      clean += " literal ";
    }
    else if (t.startsWith('"')) return false; // quoted names require manual review
    else if (/^(?:[a-z_][a-z_0-9]*|\d+(?:\.\d+)?|[(),;.\[\]+<>=!-]|\s+)$/i.test(t)) clean += t.toLowerCase();
    else return false;
  }
  const id = "[a-z_][a-z_0-9]*";
  const name = id + "(?:\\s*\\.\\s*" + id + ")?";
  const type = "(?:text|uuid|boolean|bool|integer|int|bigint|smallint|real|double precision|jsonb?|bytea|date|timestamptz|timestamp(?: with(?:out)? time zone)?|numeric(?:\\s*\\(\\s*\\d+(?:\\s*,\\s*\\d+)?\\s*\\))?|varchar(?:\\s*\\(\\s*\\d+\\s*\\))?)(?:\\s*\\[\\s*\\])?";
  const def = "(?:literal|[+-]?\\d+(?:\\.\\d+)?|true|false|null|(?:now|clock_timestamp|gen_random_uuid)\\s*\\(\\s*\\))";
  const column = id + "\\s+" + type + "(?:\\s+(?:not null|null|default\\s+" + def + "|primary key|unique))*";
  // Split only at top-level commas, keeping type parameters and composite keys intact.
  const clauses = text => {
    const parts = [];
    let depth = 0, from = 0;
    for (let i = 0; i < text.length; i++) {
      if (text[i] === "(") depth++;
      if (text[i] === ")" && --depth < 0) return [];
      if (text[i] === "," && depth === 0) { parts.push(text.slice(from, i).trim()); from = i + 1; }
    }
    return depth === 0 ? [...parts, text.slice(from).trim()] : [];
  };
  const matches = (text, pattern) => new RegExp("^" + pattern + "$").test(text);
  return clean.split(";").map(s => s.trim().replace(/\s+/g, " ")).filter(Boolean).every(s => {
    const table = s.match(new RegExp("^create table( if not exists)? (" + name + ")\\s*\\((.*)\\)$"));
    if (table) {
      const entries = clauses(table[3]);
      const key = "(?:constraint " + id + " )?primary key\\s*\\(\\s*" + id + "(?:\\s*,\\s*" + id + ")*\\s*\\)";
      if (!entries.length || !entries.every(c => matches(c, column) || matches(c, key))) return false;
      // A plain CREATE guarantees a new table if it succeeds. IF NOT EXISTS does not.
      if (!table[1]) createdTables.add(table[2]);
      return true;
    }
    const index = s.match(new RegExp("^create( unique)? index(?: concurrently)?(?: if not exists)? " + id + " on (" + name + ")\\s*\\(\\s*" + id + "(?: (?:asc|desc))?(?:\\s*,\\s*" + id + "(?: (?:asc|desc))?)*\\s*\\)(?:\\s*where\\b(.*))?$"));
    if (index && index[3] !== undefined) return !index[1] && simplePredicate(index[3]);
    if (index) return !index[1] || createdTables.has(index[2]);
    if (matches(s, "drop index(?: concurrently)?(?: if exists)? " + name + "(?: restrict)?")) return true;
    const alter = s.match(new RegExp("^alter table(?: if exists)? " + name + " (.*)$"));
    if (alter) {
      const additions = clauses(alter[1]);
      if (additions.length && additions.every(c => matches(c, "add(?: column)?(?: if not exists)? " + column) &&
        !/\b(primary key|unique)\b/.test(c) &&
        (!/\bnot null\b/.test(c) || (/\bdefault\b/.test(c) && !/\bdefault null\b/.test(c))))) return true;
    }
    const drop = s.match(new RegExp("^alter table (" + name + ") drop constraint(?: if exists)? (" + id + ")(?: restrict)?$"));
    return !!drop && foreignKeys.has(drop[1] + "." + drop[2]);
  });
}

// Compare top-level SQL, keeping literal and identifier bytes (including dollar bodies).
// Unknown quoting fails closed. Comment and whitespace gaps must never join SQL tokens.
function uncommentedSQL(sql) {
  if (sql.includes("\uFFFD") || sql.includes("\0")) return null;
  const token = /--[^\r\n]*|\/\*|[eE]'(?:''|\\[^]|[^'\\])*'|'(?:''|[^'\\])*'|"(?:""|[^"])*"|(\$(?:[a-zA-Z_\u0080-\uFFFF][a-zA-Z_0-9\u0080-\uFFFF]*)?\$)|[a-zA-Z_\u0080-\uFFFF][a-zA-Z_0-9$\u0080-\uFFFF]*|[ \t\n\r\f\v]+|[^]/y;
  const block = /\/\*|\*\//g;
  let clean = "", gap = "", blockGap = false;
  for (let m; (m = token.exec(sql));) {
    let [part, delimiter] = m;
    if (part === "/*") {
      block.lastIndex = token.lastIndex;
      let depth = 1;
      while (depth) {
        const end = block.exec(sql);
        if (!end) return null;
        depth += end[0] === "/*" ? 1 : -1;
      }
      token.lastIndex = block.lastIndex;
      blockGap = true;
      gap ||= " ";
      continue;
    }
    if (part.startsWith("--") || /^[ \t\n\r\f\v]/.test(part)) {
      gap = /[\r\n]/.test(part) ? "\n" : gap || " ";
      continue;
    }
    if (delimiter) {
      const end = sql.indexOf(delimiter, token.lastIndex);
      if (end === -1) return null;
      token.lastIndex = end + delimiter.length;
      part = sql.slice(m.index, token.lastIndex);
    } else if (part === "'" || part === '"') return null;
    // A block comment interrupts PostgreSQL's newline-based string continuation.
    if (clean.endsWith("'") && part.startsWith("'") && blockGap) clean += "/* */";
    clean += (clean ? gap : "") + part;
    gap = "";
    blockGap = false;
  }
  return clean;
}

function migrationPlan(git, base, head) {
  const changes = git("diff", "--name-status", "-z", "--no-renames", base, head, "--", "server/migrations").split("\0");
  const migrations = [], unsafe = [];
  for (let i = 0; i + 1 < changes.length; i += 2) {
    const [status, path] = [changes[i], changes[i + 1]];
    if (!path.endsWith(".up.sql")) continue;
    if (status === "A") migrations.push(path);
    else if (status === "M") {
      const before = uncommentedSQL(git("show", base + ":" + path));
      if (before === null || before !== uncommentedSQL(git("show", head + ":" + path))) unsafe.push(path);
    } else unsafe.push(path);
  }
  const sql = migrations.map(path => git("show", head + ":" + path));
  // Only an unambiguous FK declaration in the old SQL can authorize a drop.
  const foreignKeys = sql.some(s => /\bdrop\s+constraint\b/i.test(s))
    ? knownForeignKeys(git("grep", "-h", "-e", "", base, "--", ":(glob)server/migrations/*.up.sql"))
    : new Set();
  const created = new Set();
  unsafe.push(...migrations.filter((_, i) => !additiveSQL(sql[i], foreignKeys, created)));
  return { migrations, unsafe };
}

async function api(env, path, fetchImpl) {
  const res = await fetchImpl(`${env.GITHUB_API_URL}/repos/${env.GITHUB_REPOSITORY}/${path}`, { headers: { authorization: `Bearer ${env.GH_TOKEN}`, accept: "application/vnd.github+json" } });
  if (!res.ok) throw new GateError(`GitHub API ${path} failed with HTTP ${res.status}`);
  return res.json();
}

// The start of the 8-hour slot a time falls in: 06:17, 14:17 or 22:17 ICT (07:17 UTC and every 8 h).
export const slot = (ms, period = 8 * 3600e3, start = (7 * 60 + 17) * 60e3) => Math.floor((ms - start) / period) * period + start;

const SLOT_LENGTH = 8 * 3600e3;
const SLOT_LIMIT = 3;
const FAILED_LOOKUP_LIMIT = 16;
const RECENT_LOOKUP_LIMIT = 4;
const SLOT_REPORT = /^slot ([0-9a-f]{40})$/;

function slotRecord(jobs) {
  const report = jobs.find((job) => SLOT_REPORT.test(job.name) && job.conclusion !== "skipped");
  if (report?.conclusion && report.conclusion !== "cancelled") {
    const passed = (name) => report.steps?.some((step) => step.name === name && step.conclusion === "success");
    const states = [
      ["Safe to retry", "retry"],
      ["Approval required", "approval"],
      ["Baseline blocked", "blocked"],
      ["Slot shipped", "shipped"],
      ["Slot satisfied", "satisfied"],
    ];
    return { sha: report.name.slice(5), state: states.find(([name]) => passed(name))?.[1] ?? "closed" };
  }
  // Legacy runs and interrupted runs may only have the deploy job. Once that
  // job started, treat a missing outcome as unsafe to retry.
  const deploy = jobs.find((job) => /^deploy [0-9a-f]{40}$/.test(job.name) && job.conclusion !== "skipped");
  if (deploy) {
    const verified = jobs.some((job) => job.name === "verify" && job.conclusion === "success");
    return { sha: deploy.name.slice(7), state: deploy.conclusion === "success" && verified ? "shipped" : "closed" };
  }
}

async function hasClosedMark(request, sha, repository) {
  const mark = `cd-closed-${sha}`;
  const { artifacts } = await request(`actions/artifacts?per_page=100&name=${mark}`);
  for (const artifact of artifacts) {
    const source = artifact.workflow_run;
    if (artifact.name !== mark || artifact.expired || !source?.id || source.head_branch !== "main" ||
        source.repository_id !== source.head_repository_id) continue;
    const run = await request(`actions/runs/${source.id}`);
    if (run.path === DEPLOY && run.repository?.full_name === repository &&
        run.head_branch === "main" && SLOT_EVENTS.includes(run.event)) return true;
  }
  return false;
}

// Automatic triggers share the slot concurrency group. Only explicit pre-cutover
// stops can spend another attempt, even when a newer commit has become green.
export async function candidate(env, fetchImpl = fetch) {
  const request = (path) => api(env, path, fetchImpl);
  const id = Number(env.GITHUB_RUN_ID);
  const run = await request(`actions/runs/${id}`);
  const start = slot(Date.parse(run.created_at));
  if (env.GITHUB_RUN_ATTEMPT === "1" && Date.parse(run.run_started_at) >= start + SLOT_LENGTH) {
    return { tried: true, stop: "the queued attempt started after its slot ended" };
  }
  const isClosed = (sha) => hasClosedMark(request, sha, env.GITHUB_REPOSITORY);
  const approveRerun = async (sha, alreadyClosed = false) => {
    fail(alreadyClosed || await isClosed(sha) ? [`the original attempt for ${sha} is closed after a deploy or unknown failure`] : []);
    return { sha, tried: false };
  };
  if (env.GITHUB_RUN_ATTEMPT > 1) {
    // An authorized rerun approves the originally selected SHA, not a later green commit.
    const { jobs } = await request(`actions/runs/${id}/attempts/1/jobs?per_page=100`);
    const original = slotRecord(jobs);
    if (original) return approveRerun(original.sha, original.state === "closed");
  }
  // The cutoff for legacy manual reruns is unchanged. New attempts re-resolve main.
  const best = await latestGreenMain(request, env.GITHUB_RUN_ATTEMPT > 1 ? start : start + SLOT_LENGTH - 1);
  if (!best) throw new GateError("no main commit had green CI for this slot");
  if (env.GITHUB_RUN_ATTEMPT > 1) return approveRerun(best.head_sha);

  const sha = best.head_sha;
  const since = Math.min(start, Date.parse(best.created_at ?? best.updated_at));
  const end = start + SLOT_LENGTH;
  const iso = (ms) => new Date(ms).toISOString().replace(".000", "");
  const listRuns = (status, limit, range = `${iso(start)}..${iso(end - 1000)}`) => {
    const created = encodeURIComponent(range);
    return request(`actions/workflows/cd-deploy.yml/runs?branch=main&status=${status}&per_page=${limit}&created=${created}`);
  };
  const earlier = (r) => SLOT_EVENTS.includes(r.event) && r.id !== id && Date.parse(r.created_at) < end;
  const read = async (r) => ({
    record: slotRecord((await request(`actions/runs/${r.id}/jobs?per_page=100`)).jobs),
    sameSlot: Date.parse(r.created_at) >= start,
  });
  const [failed, timedOut, cancelled, successful] = await Promise.all([
    listRuns("failure", FAILED_LOOKUP_LIMIT),
    listRuns("timed_out", FAILED_LOOKUP_LIMIT),
    listRuns("cancelled", RECENT_LOOKUP_LIMIT),
    listRuns("success", RECENT_LOOKUP_LIMIT),
  ]);
  const failures = [...failed.workflow_runs, ...timedOut.workflow_runs].filter(earlier);
  const stop = (reason) => ({
    sha, tried: true, stop: reason,
    ...(failures.length && { reportedBy: failures[0].id }),
  });
  const closed = (target) => stop(`deployment of ${target} failed after cutover began or its outcome is unknown`);
  if (failed.total_count + timedOut.total_count > FAILED_LOOKUP_LIMIT || failures.length > FAILED_LOOKUP_LIMIT) {
    return stop("too many failed runs to verify retry safety");
  }
  // Cancelled ticks are often displaced while queued. Use a small recent sample;
  // the E5 plan also refuses to proceed if an interrupted cutover armed the host.
  const records = await Promise.all([...failures, ...cancelled.workflow_runs.filter(earlier)].map(read));
  let attempts = 0;
  let approval = false;
  for (const { record, sameSlot } of records) {
    if (!record) continue;
    if (record.state === "closed" && (sameSlot || record.sha === sha)) {
      return closed(record.sha);
    }
    if ((record.state === "shipped" && sameSlot) || (record.sha === sha && ["satisfied", "shipped"].includes(record.state))) return { sha, tried: true };
    if (sameSlot && ["retry", "blocked"].includes(record.state)) attempts++;
    if (sameSlot && record.sha === sha && record.state === "approval") approval = true;
  }

  // The deployment record is independent of the number of successful no-op ticks.
  const deployments = await request(`deployments?environment=e5-production&per_page=${RECENT_LOOKUP_LIMIT}`);
  for (const deployment of deployments) {
    const created = Date.parse(deployment.created_at);
    if (created < start || created >= end) continue;
    const [status] = await request(`deployments/${deployment.id}/statuses?per_page=1`);
    if (status?.state !== "success") continue;
    const runPrefix = `${env.GITHUB_SERVER_URL ?? "https://github.com"}/${env.GITHUB_REPOSITORY}/actions/runs/`;
    const publisher = status.log_url?.startsWith(runPrefix) && /^(\d+)(?:\/|$)/.exec(status.log_url.slice(runPrefix.length));
    if (publisher) {
      const source = await request(`actions/runs/${publisher[1]}`);
      if (Date.parse(source.created_at) < start) continue;
    }
    return { sha, tried: true };
  }
  const recent = await Promise.all(successful.workflow_runs.filter(earlier).map(read));
  if (recent.some(({ record, sameSlot }) => record &&
    ((record.state === "shipped" && sameSlot) || (record.sha === sha && ["satisfied", "shipped"].includes(record.state))))) {
    return { sha, tried: true };
  }
  if (await isClosed(sha)) return closed(sha);
  // Check recent runs that may predate the artifact or have stopped before it was saved.
  // Their failures must not consume this slot's history or retry budget.
  if (since < start) {
    const range = `${iso(since)}..${iso(start - 1000)}`;
    const older = await Promise.all(["failure", "timed_out", "cancelled"].map(
      (status) => listRuns(status, RECENT_LOOKUP_LIMIT, range),
    ));
    const records = await Promise.all(older.flatMap(({ workflow_runs }) => workflow_runs.filter(earlier)).map(read));
    if (records.some(({ record }) => record?.sha === sha && record.state === "closed")) return closed(sha);
  }
  if (approval) {
    return { sha, tried: true, notice: "This candidate still needs approval. See the failed approval attempt for the authorized rerun." };
  }
  if (attempts >= SLOT_LIMIT) return stop(`the slot reached its ${SLOT_LIMIT}-attempt limit`);
  return { sha, tried: false };
}

export function slotResult({ plan, planResult, deploy, cutoverStep, verify, cutover, authorize, build, state, notice }) {
  if (verify === "success" && cutover === "true") return { state: "shipped", reason: "Cutover verified." };
  if (["current", "unchanged"].includes(plan) || verify === "success") return { state: "satisfied", reason: "The candidate is verified or no image needs deploying." };
  if (notice) return { state: "approval", reason: notice };
  if (plan === "approval") return { state: "approval", reason: "Migration approval required. See the plan job for the migration list and authorized rerun." };
  if (deploy === "skipped" && (build === "failure" || authorize === "failure")) {
    return { state: "retry", reason: "Qualification lookup or image build failed before deploy." };
  }
  if (plan === "blocked") return { state: "blocked", reason: "The E5 baseline is unhealthy or blocked. See the plan job." };
  if ((deploy === "skipped" && planResult === "failure") || (deploy === "failure" && cutoverStep === "skipped")) {
    return { state: "retry", reason: "The deploy plan or artifact admission failed before cutover." };
  }
  if (["pull-failed", "registry-failed"].includes(state)) {
    return { state: "retry", reason: "Registry login or image pull failed before cutover." };
  }
  return { state: "closed", reason: "Deploy or verification failed without a confirmed pre-cutover stop. See the plan, deploy and verify job logs." };
}

// A run that may hold a qualification record. A slot builds inside its own cd-deploy.yml run, where
// only the build job's result says whether the record is good: the run may still be going or fail later.
async function buildRun(env, id, fetchImpl) {
  const run = await api(env, `actions/runs/${id}`, fetchImpl);
  if (run.path !== DEPLOY) return run;
  const { jobs } = await api(env, `actions/runs/${id}/jobs?filter=all&per_page=100`, fetchImpl);
  return { ...run, conclusion: jobs.some((j) => j.name === "build / build" && j.conclusion === "success") ? "success" : "failure" };
}

// Who merged the pull request whose merge commit on main is sha; "" when none did.
export async function merger(env, sha, fetchImpl = fetch) {
  const pr = (await api(env, `commits/${sha}/pulls`, fetchImpl)).find((p) => p.merged_at && p.base?.ref === "main" && p.merge_commit_sha === sha);
  return pr ? ((await api(env, `pulls/${pr.number}`, fetchImpl)).merged_by?.login ?? "") : "";
}

// The run behind an unexpired qualification record for sha, preferring a successful one over a
// cancelled or failed attempt. admit() decides whether it is trusted. With
// `optional`, nothing but a successful run is returned.
export async function qualification(env, sha, fetchImpl = fetch, optional = false) {
  const found = (await api(env, `actions/artifacts?per_page=100&name=cd-qualification-${sha}`, fetchImpl)).artifacts?.filter((a) => !a.expired) ?? [];
  if (!found.length && !optional) throw new GateError(`no unexpired qualification record for ${sha}; it was not built on the build runner yet`);
  let first;
  for (const a of found) {
    const run = await buildRun(env, a.workflow_run?.id, fetchImpl);
    if (run.conclusion === "success") return run;
    first ??= run;
  }
  return optional ? undefined : first;
}

// Admits a qualification record only from a successful cd-qualification.yml build of this
// repository's main, run on its own or inside a slot of cd-deploy.yml, for the candidate, and
// returns the two pinned refs to deploy.
export function admit(ev, run, { sha, repository }) {
  const errors = [];
  try { verify(ev, { sha, repository }); } catch (err) { if (!(err instanceof GateError)) throw err; errors.push(err.message); }
  const inSlot = run.path === DEPLOY;
  if (run.path !== QUALIFY && !inSlot) errors.push(`run ${run.id} is not a cd-qualification.yml run`);
  if (run.repository?.full_name !== repository) errors.push(`run ${run.id} is from ${run.repository?.full_name}`);
  if (run.head_branch !== "main" || !(inSlot ? SLOT_EVENTS : ["push", "workflow_dispatch"]).includes(run.event)) errors.push(`run ${run.id} is not ${inSlot ? "a slot of main" : "a main push or manual run"}`);
  if (run.conclusion !== "success") errors.push(`run ${run.id} did not succeed`);
  if (String(ev.run?.id) !== String(run.id)) errors.push(`record names run ${ev.run?.id}, not ${run.id}`);
  fail(errors);
  const ref = (kind) => `${ev.images[kind].image}@${ev.images[kind].digest}`;
  return { backend: ref("backend"), web: ref("web"), version: ev.version };
}

const HOST_KEYS = ["COMPOSE", "HEALTH_URL", "READY_URL", "STATE_DIR", "BACKEND_CONTAINER", "WEB_CONTAINER"];
const seconds = (v, d) => (/^\d+$/.test(v ?? "") ? Number(v) : d);

// Resolve the published container port, never the public ingress that a hold can close.
function publishedOrigin(run, podman, container, env) {
  const r = run(podman, ["port", container], { encoding: "utf8", timeout: 60_000, env });
  const [, host, port] = (r.status === 0 && r.stdout.match(/\/tcp -> (\S+):(\d+)/)) || [];
  return port ? `http://${host === "0.0.0.0" ? "127.0.0.1" : host}:${port}` : "";
}

function checkHoldHealth(cfg, run, podman, env) {
  if (!cfg.PROXY_STATE_DIR) return;
  const base = publishedOrigin(run, podman, cfg.BACKEND_CONTAINER, env);
  fail(["HEALTH_URL", "READY_URL"].filter((key) => {
    try {
      const url = new URL(cfg[key]);
      return !base || url.origin !== base || url.hostname !== "127.0.0.1";
    } catch { return true; }
  }).map((key) => `${key} must bypass the hold proxy: use the backend's published loopback HTTP port`));
}

// Cuts E5 over to the candidate's pinned digests and reads it back; on failure restores the
// predecessor by digest when the schema allows. State lives in STATE_DIR/marker.json: only a
// `clear` marker whose commit and digests match what E5 runs lets a cutover start. With `verify`,
// a later job checks that E5 still serves that baseline and recreates dead containers at most once.
// `plan` (with dryRun) says before any build whether the candidate is worth one.
export async function cutover(o, deps = {}) {
  const { run = spawnSync, fetchImpl = fetch, sleep = (ms) => new Promise((r) => setTimeout(r, ms)), log = console.log, summary = (line) => {
    if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, line + "\n");
  }, served = () => {}, pullFailed = () => {}, baselineBlocked = () => {} } = deps;
  const cfg = Object.fromEntries(readFileSync(o.config, "utf8").split("\n").map((l) => l.match(/^([A-Z_]+)=(.*)$/)).filter(Boolean).map((m) => [m[1], m[2]]));
  fail(HOST_KEYS.filter((k) => !cfg[k]).map((k) => `host config lacks ${k}`));
  const podman = cfg.PODMAN || "podman";
  // When a job ends, its runner kills every process whose environment holds the job's tracking id.
  // conmon and rootlessport inherit the environment of whatever starts a container.
  const { RUNNER_TRACKING_ID: _, ...env } = process.env;
  const invoke = (cmd, args, timeout) =>
    run(cmd, args, { encoding: "utf8", timeout, maxBuffer: 64 * 1024 * 1024, env });
  const exec = (cmd, args, trim = true, timeout = 900_000) => {
    const r = invoke(cmd, args, timeout);
    if (r.error || r.status !== 0) {
      const detail = (r.error?.message ?? r.stderr ?? "").trim().split("\n").pop();
      throw new GateError(`${cmd} ${args[0] ?? ""} failed: ${detail}`, { cause: r.error });
    }
    return trim ? (r.stdout ?? "").trim() : (r.stdout ?? "");
  };
  if (!o.verify) checkHoldHealth(cfg, run, podman, env);
  const markerPath = join(cfg.STATE_DIR, "marker.json");
  const save = (m) => {
    if (o.dryRun) return;
    mkdirSync(cfg.STATE_DIR, { recursive: true, mode: 0o700 });
    writeFileSync(`${markerPath}.tmp`, `${JSON.stringify(m, null, 2)}\n`);
    renameSync(`${markerPath}.tmp`, markerPath);
  };
  const job = { run: o.run, attempt: o.attempt, runner: o.runner };
  const inspect = (kind, container) => {
    const r = run(podman, ["inspect", container, "--format", "{{.ImageName}}|{{.ImageDigest}}|{{.State.Status}}"], { encoding: "utf8", timeout: 60_000, env });
    if (r.error || r.status !== 0) {
      return { error: `${kind} container ${container}: inspect ${r.error?.code === "ETIMEDOUT" ? "timeout" : "failed"}` };
    }
    const [name, digest, status] = r.stdout.trim().split("|");
    const image = name && digest ? `${name.replace(/@.*$/, "").replace(/:[^/]*$/, "")}@${digest}` : "";
    const error = status !== "running" ? `state ${status || "unknown"}` : !image ? "image digest unreadable" : "";
    return { image, error: error && `${kind} container ${container}: ${error}` };
  };
  const probe = async (name, url) => {
    const timeoutSeconds = 10;
    const signal = AbortSignal.timeout(timeoutSeconds * 1000);
    let status;
    try {
      const res = await fetchImpl(url, { signal });
      status = `HTTP ${res.status}`;
      if (res.ok && name === "/health") {
        const body = await res.json();
        const sha = typeof body?.commit === "string" && SHA.test(body.commit) ? body.commit : "";
        return { sha, error: body?.status === "ok" && sha ? "" : `${name}: ${status}, missing healthy commit` };
      }
      if (res.ok) return {};
      const checks = name === "/readyz" ? (await res.json())?.checks : undefined;
      return { error: `${name}: ${status}${checks ? `, checks=${JSON.stringify(checks)}` : ""}` };
    } catch (err) {
      if (signal.aborted || err.name === "TimeoutError") {
        return { error: `${name}: client timeout (${timeoutSeconds} s)${status ? ` reading ${status} response` : ""}` };
      }
      const reason = status ? "invalid JSON" : "request failed";
      return { error: `${name}: ${status ? `${status}, ` : ""}${reason}` };
    }
  };
  const live = async () => {
    // Ask the published port for both a page and an API call it proxies to the backend.
    const base = publishedOrigin(run, podman, cfg.WEB_CONTAINER, env);
    const [health, ready, login, config] = await Promise.all([
      probe("/health", cfg.HEALTH_URL),
      probe("/readyz", cfg.READY_URL),
      base && probe("/login", `${base}/login`),
      base && probe("/api/config", `${base}/api/config`),
    ]);
    // Read identity independently of health so a failed probe can't hide drift.
    const backend = inspect("backend", cfg.BACKEND_CONTAINER);
    const web = inspect("web", cfg.WEB_CONTAINER);
    const errors = [health.error, ready.error, login?.error, config?.error,
      !base && "web /login and /api/config: published port unavailable", backend.error, web.error].filter(Boolean);
    return { sha: health.sha, backend: backend.image, web: web.image, errors, backendReady: !health.error && !ready.error && !backend.error };
  };
  const pick = ({ sha, backend, web }) => ({ sha, backend, web });
  const changes = (s, t) => ["sha", "backend", "web"]
    .filter((k) => s[k] && s[k] !== t[k])
    .map((k) => `${k === "sha" ? "commit" : k} changed: ${s[k]} != ${t[k]}`);
  const same = (s, t) => !s.errors.length && !changes(s, t).length;
  const found = (s, t) => [...changes(s, t), ...s.errors].join("; ");
  const readySeconds = seconds(cfg.READY_SECONDS, 180);
  const settle = async (t, wait = readySeconds) => {
    const end = Date.now() + wait * 1000;
    for (;;) {
      const s = await live();
      if (same(s, t)) return s;
      log(`E5 readback failed: ${found(s, t)}`);
      if (changes(s, t).length || Date.now() >= end) return s;
      await sleep(1000);
    }
  };
  const override = join(cfg.STATE_DIR, "images.yml");
  const project = (container) => {
    if (container) return exec(podman, ["inspect", container, "--format",
      '{{index .Config.Labels "io.podman.compose.project"}}'], true, 5_000);
    // Recovery may find both app containers missing. Match the Compose-generated names.
    const name = cfg.BACKEND_CONTAINER.match(/^(.+)_backend_1$/)?.[1];
    return cfg.WEB_CONTAINER === `${name}_frontend_1` ? name : "";
  };
  const postgres = (name) => {
    fail(!name || name === "<no value>" ? ["cannot identify the Podman Compose project"] : []);
    const id = exec(podman, ["ps", "-aq", "--filter", `label=io.podman.compose.project=${name}`,
      "--filter", "label=com.docker.compose.service=postgres"], true, 5_000);
    fail(!/^[a-f0-9]{12,64}$/.test(id) ? [`expected one Postgres container in Compose project ${name}`] : []);
    return id;
  };
  const logSchedulerContext = () => {
    let systemdRun = "unavailable";
    try {
      const lookup = run("/bin/sh", ["-c", "command -v systemd-run"],
        { encoding: "utf8", env, timeout: 1_000, maxBuffer: 4096 });
      if (!lookup.error && lookup.status === 0) systemdRun = lookup.stdout.trim();
    } catch {
      // The lookup is diagnostic only.
    }
    const fields = [
      ["DISABLE_HC_SYSTEMD", env.DISABLE_HC_SYSTEMD, /^(?:true|false|[01])$/i],
      ["XDG_RUNTIME_DIR", env.XDG_RUNTIME_DIR, /^\/run\/user\/\d+$/],
      ["DBUS_SESSION_BUS_ADDRESS", env.DBUS_SESSION_BUS_ADDRESS, /^unix:path=\/run\/user\/\d+\/bus(?:,guid=[a-f0-9]{32})?$/i],
      ["systemd-run", systemdRun, /^(?:unavailable|\/[\w./-]{1,240}\/systemd-run)$/],
    ];
    const context = fields.map(([key, value, safe]) =>
      `${key}=${JSON.stringify(value == null ? "unset" : value === "" || safe.test(value) ? value : "[redacted]")}`);
    log(`Podman health scheduler context: ${context.join(" ")}`);
  };
  const logSchedulerStderr = (stderr) => {
    // Actions logs are public. Drop credential-looking lines and mask inherited values
    // before truncating, so a truncated credential cannot escape the check.
    const privateValues = Object.entries(env)
      .filter(([key, value]) => value && (value.length >= 8 || /token|secret|password|credential|key/i.test(key)))
      .flatMap(([, value]) => value.split(/\r?\n/).filter(Boolean))
      .sort((a, b) => b.length - a.length);
    let count = 0;
    for (const line of (stderr ?? "").split(/\r?\n/)) {
      if (!/health|timer|systemd|dbus|level=(warning|error)/i.test(line)) continue;
      if (/::|[\x00-\x1f\x7f]|authorization|credential|password|secret|token|:\/\/[^ /]*@/i.test(line)) continue;
      const redacted = privateValues.reduce((message, value) => message.replaceAll(value, "[redacted]"), line);
      log(`Podman preflight stderr: ${redacted.slice(0, 500)}`);
      if (++count === 20) break;
    }
  };
  const checkScheduler = async (name) => {
    const id = postgres(name);
    const image = exec(podman, ["inspect", id, "--format", "{{.Image}}"], true, 5_000);
    const probeName = `cd-health-${randomUUID()}`;
    let status = "unknown|0";
    try {
      try { logSchedulerContext(); } catch { /* Best effort. */ }
      const start = invoke(podman, ["--log-level=debug", "run", "--detach", "--rm", "--name", probeName,
        "--pull=never", "--network=none", "--image-volume=ignore", "--entrypoint", "/bin/sleep",
        "--health-cmd=/bin/true", "--health-interval=2s", image, "30"], 15_000);
      try { logSchedulerStderr(start.stderr); } catch { /* Best effort. */ }
      if (start.error || start.status !== 0) {
        const detail = start.error?.code ?? (start.status == null ? "no exit status" : `exit ${start.status}`);
        throw new GateError(`Podman probe start failed: ${detail}`, { cause: start.error });
      }
      for (let i = 0; i < 4; i++) {
        status = exec(podman, ["inspect", probeName, "--format",
          "{{.State.Health.Status}}|{{len .State.Health.Log}}"], true, 5_000);
        if (status.startsWith("healthy|")) break;
        if (i < 3) await sleep(2_000);
      }
    } catch (err) {
      if (!(err instanceof GateError)) throw err;
      status = err.message;
    } finally {
      try {
        // The probe's PID 1 can ignore SIGTERM. Skip the default stop grace period.
        exec(podman, ["rm", "-f", "--time", "0", "--ignore", probeName], true, 10_000);
      } catch (err) {
        if (!(err instanceof GateError)) throw err;
        const warning = `WARNING: Podman health scheduler probe cleanup failed (${probeName}): ${err.message}`;
        log(warning);
        summary(warning);
      }
    }
    const line = status.startsWith("healthy|")
      ? "Podman health scheduler preflight: automatic check passed."
      : `WARNING: Podman health scheduler preflight did not pass (${status}); cutover will check Postgres directly.`;
    log(line);
    summary(line);
  };
  const up = async (t, name) => {
    // Create with the original dependency graph. Start in order after checking Postgres ourselves,
    // so Compose cannot enter its unbounded service_healthy wait.
    writeFileSync(override, `services:\n  backend:\n    image: ${t.backend}\n  frontend:\n    image: ${t.web}\n    stop_grace_period: 2s\n`);
    exec(cfg.COMPOSE, ["-f", override, "up", "--no-start", "--no-build", "backend", "frontend"]);
    const id = postgres(name);
    exec(podman, ["start", id], true, 15_000);
    const deadline = performance.now() + 60_000;
    let reason = "no successful health check";
    for (let attempt = 0; attempt < 20 && performance.now() < deadline; attempt++) {
      const check = run(podman, ["healthcheck", "run", id], { encoding: "utf8", env,
        timeout: Math.max(1, Math.min(5_000, Math.floor(deadline - performance.now()))) });
      if (check.status === 0) {
        exec(podman, ["start", cfg.BACKEND_CONTAINER]);
        exec(podman, ["start", cfg.WEB_CONTAINER]);
        return;
      }
      reason = check.error?.message || check.stderr?.trim() || check.stdout?.trim() || `health check exited ${check.status}`;
      if (attempt < 19 && performance.now() < deadline) await sleep(Math.min(3_000, deadline - performance.now()));
    }
    const health = run(podman, ["inspect", id, "--format", "{{range .State.Health.Log}}{{.Output}}{{end}}"],
      { encoding: "utf8", timeout: 3_000, env });
    if (health.status === 0 && health.stdout?.trim()) reason += `: ${health.stdout.trim().split("\n").at(-1)}`;
    fail([`Postgres did not pass its health check within the 60s budget: ${reason.replace(/\s+/g, " ")}`]);
  };

  // Frees the disk of releases other than these. Without --force podman keeps an image that a
  // container uses. A failure here only leaves an image behind.
  const removeOldImages = (releases) => {
    const keep = releases.flatMap((t) => [t.backend, t.web]);
    const names = keep.map((ref) => `${ref.split("@")[0]}@`);
    const listed = run(podman, ["images", "--format", "json"], { encoding: "utf8", timeout: 60_000, env });
    for (const { Id, RepoDigests } of listed.status === 0 ? JSON.parse(listed.stdout) : []) {
      if (!RepoDigests?.some((d) => names.some((n) => d.startsWith(n))) || RepoDigests.some((d) => keep.includes(d))) continue;
      log(`old image ${RepoDigests[0]}: ${run(podman, ["rmi", Id], { encoding: "utf8", timeout: 120_000, env }).status === 0 ? "removed" : "kept, podman refused"}`);
    }
  };

  // With the proxy of deploy/cd/proxy, requests wait during a swap. Published ports listen on 127.0.0.1
  // only, so 127.0.0.2 refuses every try until the release, without a DNS lookup.
  const upstream = (to) => {
    if (!cfg.PROXY_STATE_DIR) return;
    mkdirSync(cfg.PROXY_STATE_DIR, { recursive: true });
    const file = join(cfg.PROXY_STATE_DIR, "upstream");
    writeFileSync(`${file}.tmp`, `${to}\n`);
    renameSync(`${file}.tmp`, file);
  };
  const [hold, release] = [() => upstream("127.0.0.2"), () => upstream("127.0.0.1")];

  const m = existsSync(markerPath) ? JSON.parse(readFileSync(markerPath, "utf8")) : null;
  if (o.verify) {
    release(); // a deploy job that was killed may have left requests held
    if (!m) fail(["no runner baseline on E5"]);
    const s = await settle(m, Math.min(readySeconds, 30));
    const errors = [];
    if (m.state !== "clear") errors.push(`deployments are ${m.state}: ${m.reason ?? "a cutover did not finish"}`);
    if (m.sha !== o.sha) errors.push(`the E5 baseline is ${m.sha}, not the candidate ${o.sha}`);
    for (const [kind, name] of [["backend", cfg.BACKEND_CONTAINER], ["web", cfg.WEB_CONTAINER]]) {
      const observed = s[kind];
      const image = observed && observed !== m[kind] ? observed : inspect(kind, name).image;
      if (image && image !== m[kind]) errors.push(`${kind} ${image} is not the pinned ${m[kind]}`);
    }
    if (s.sha && s.sha !== m.sha) errors.push(`commit ${s.sha} is not the baseline ${m.sha}`);
    // `served` goes to the record job: this candidate after a passed check, or the commit its
    // rollback restored. That second case still fails, because deployments are suspended.
    const rolledBack = m.rolledBackFrom === o.sha;
    if (same(s, m) && (!errors.length || rolledBack)) served(m.sha, rolledBack && m.job?.run === o.run);
    if (same(s, m)) return (fail(errors), "verified");
    const dead = `E5 does not serve its baseline after the deploy job ended: ${found(s, m)}`;
    if (o.deployState !== "deployed") errors.push(`deploy job reported ${o.deployState || "no cutover state"}`);
    if (errors.length) fail([dead, ...errors, "not recreated: recovery requires a finished cutover of this candidate"]);
    // Safe with migrations: the deploy job saw these digests ready, so their migrations are applied and
    // the entrypoint's migrate step has nothing to do. `up` alone keeps a container that looks Up, and
    // one without conmon cannot be restarted. The job fails either way, because E5 was down.
    const backendDead = !s.backendReady || s.backend !== m.backend;
    const name = project(s.web ? cfg.WEB_CONTAINER : s.backend ? cfg.BACKEND_CONTAINER : "");
    for (const c of [cfg.WEB_CONTAINER, ...(backendDead ? [cfg.BACKEND_CONTAINER] : [])]) exec(podman, ["rm", "-f", "--ignore", c]);
    await up(m, name);
    const after = await settle(m);
    fail([dead, `recreated once from the pinned digests: ${same(after, m) ? "E5 serves again; find what stopped it before the next deployment" : `still not serving: ${found(after, m)}`}`]);
  }
  const now = await live();
  const current = () => (log(`E5 already runs ${o.sha}; nothing to deploy`), "current");
  if (o.adopt) {
    fail(same(now, o) ? [] : [`cannot adopt: ${found(now, o)}`]);
    save({ state: "clear", ...pick(now), adopted: true, job });
    return current();
  }
  if (!m) {
    baselineBlocked();
    fail(["no runner baseline on E5; an allowed actor must check E5 and dispatch with adopt"]);
  }
  if (m.state !== "clear") {
    baselineBlocked();
    fail([`deployments are ${m.state}: ${m.reason ?? "a cutover did not finish"}; an allowed actor must check E5 and dispatch with adopt`]);
  }
  if (!same(now, m)) {
    baselineBlocked();
    const reason = `E5 differs from the last runner deployment: ${found(now, m)}`;
    save({ ...m, state: "suspended", reason, job });
    fail([reason]);
  }
  if (o.sha === m.sha) return current();
  const contains = (a, b) => run("git", ["merge-base", "--is-ancestor", b, a], { encoding: "utf8" }).status === 0;
  if (o.plan && contains(m.sha, o.sha)) return (log(`E5 already runs ${m.sha}, which contains ${o.sha}`), "current");
  if (!contains(o.sha, m.sha)) fail([`stale candidate: ${o.sha} does not descend from the live ${m.sha}`]);
  if (o.plan && !exec("git", ["diff", "--name-only", m.sha, o.sha, "--", ...IMAGE_INPUTS])) return (log(`nothing between ${m.sha} and ${o.sha} changes an image`), "unchanged");
  const { migrations, unsafe } = migrationPlan((...args) => exec("git", args, false), m.sha, o.sha);
  const compatible = !unsafe.length;
  if (o.automatic && !compatible) {
    log("::notice::" + o.sha + " has destructive or unknown migrations: " + unsafe.join(", ") + ". To deploy it, an allowed actor runs: gh run rerun " + o.run + " -R " + o.repository);
    return "approval";
  }
  const rollback = !migrations.length || (o.slot && compatible);
  const target = pick(o);
  const previous = pick(m);
  log(JSON.stringify({ from: previous, to: target, migrations, rollback: rollback ? "by digest" : "blocked by new migrations" }));
  if (migrations.length && !cfg.BACKUP) fail(["the candidate adds migrations; the host config needs a BACKUP command"]);
  if (o.dryRun) return "planned";

  // Pull before arming: a registry failure must neither suspend deployments nor start an outage.
  const authFailure = /unauthorized|forbidden|denied|authentication required|invalid credentials|\b(?:401|403)\b/i;
  const transient = /blob unknown|connection (?:reset|refused|aborted)|timed? out|timeout|unexpected EOF|network is unreachable|no route to host|temporary failure in name resolution|context deadline exceeded|ECONNRESET|ETIMEDOUT|EAI_AGAIN/i;
  for (const image of [target.backend, target.web]) {
    for (let attempt = 1; ; attempt++) {
      try {
        exec(podman, ["pull", image]);
        break;
      } catch (err) {
        // Only retry Podman diagnostics. A local timeout already consumed 900 s of the job.
        if (!(err instanceof GateError)) throw err;
        if (err.cause || attempt >= 3 || authFailure.test(err.message) || !transient.test(err.message)) {
          pullFailed();
          throw err;
        }
        log(`Retrying candidate pull after attempt ${attempt}`);
        await sleep(attempt * 5000);
      }
    }
  }
  const name = project(cfg.BACKEND_CONTAINER);
  await checkScheduler(name);
  save({ ...m, state: "armed", reason: `cutover to ${o.sha} by run ${o.run} did not finish`, job });
  if (migrations.length) exec(cfg.BACKUP, []);
  const apply = async (t) => {
    let s;
    try {
      exec(podman, ["pull", t.backend]);
      exec(podman, ["pull", t.web]);
      hold();
      await up(t, name);
      s = await settle(t);
    } catch (err) {
      if (!(err instanceof GateError)) throw err;
      return err.message;
    } finally {
      release();
    }
    if (!same(s, t)) return `readback found ${found(s, t)}`;
    // Extend observation past the deadline only to resolve an outstanding failure.
    let bad = 0;
    for (let left = seconds(cfg.OBSERVE_SECONDS, 120); left > 0 || bad > 0; left -= 10) {
      await sleep(10_000);
      const sample = await live();
      if (same(sample, t)) {
        bad = 0;
        continue;
      }
      const reason = `E5 observation window sample failed: ${found(sample, t)}`;
      log(reason);
      if (changes(sample, t).length) return reason;
      if (++bad === 3) return `${reason} (3 consecutive bad samples)`;
    }
    return "";
  };
  const error = await apply(target);
  if (!error) {
    save({ state: "clear", ...target, job, previous });
    removeOldImages([target, previous]);
    return "deployed";
  }
  if (!rollback) {
    const reason = `${error}; rollback blocked: ${o.sha} adds migrations ${migrations.join(", ")}`;
    save({ state: "suspended", ...target, reason, job, previous });
    fail([reason]);
  }
  const back = await apply(previous);
  const reason = back ? `${error}; rollback to ${m.sha} failed: ${back}` : `${error}; rolled back to ${m.sha}`;
  save({ state: "suspended", ...(back ? target : previous), reason, job, previous, ...(back ? {} : { rolledBackFrom: o.sha }) });
  fail([reason]);
}

// Compare both real paths: Node may or may not resolve symlinks in import.meta.url and argv[1].
if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  const [cmd, arg] = process.argv.slice(2);
  const env = process.env;
  const output = (o) => (env.GITHUB_OUTPUT && appendFileSync(env.GITHUB_OUTPUT, Object.entries(o).map(([k, v]) => `${k}=${v}\n`).join("")), JSON.stringify(o));
  const slotOptions = { slot: SLOT_EVENTS.includes(env.GITHUB_EVENT_NAME), automatic: SLOT_EVENTS.includes(env.GITHUB_EVENT_NAME) && env.GITHUB_RUN_ATTEMPT === "1", run: env.GITHUB_RUN_ID, repository: env.GITHUB_REPOSITORY };
  const commands = {
    migrations: () => {
      const git = (...args) => {
        const r = spawnSync("git", args, { encoding: "utf8", maxBuffer: 64 * 1024 * 1024 });
        if (r.status !== 0) throw new GateError("migration notice could not read git history");
        return r.stdout;
      };
      const { unsafe } = migrationPlan(git, arg, "HEAD");
      if (unsafe.length) {
        const message = "Scheduled deploy needs approval for migrations: " + unsafe.join(", ");
        if (process.argv[4] === "--strict") {
          throw new GateError(message
            + ". Use additive SQL or split out the migration for separate deployment approval."
            + " Add migration-deploy-approved only after Cheese approves the deploy."
            + " Merging blocks later scheduled deploys until an authorized actor reruns the slot.");
        }
        console.log("::notice::" + message);
      }
      return "migration notice checked";
    },
    // Runs again in the deploy job, so a job-only rerun cannot skip the actor check.
    authorize: async () => {
      const isSlot = SLOT_EVENTS.includes(env.GITHUB_EVENT_NAME);
      const c = !isSlot ? {} : env.CANDIDATE_SHA ? { sha: env.CANDIDATE_SHA } : await candidate(env);
      if (c.stop) {
        const prior = c.reportedBy && `${env.GITHUB_SERVER_URL}/${env.GITHUB_REPOSITORY}/actions/runs/${c.reportedBy}`;
        const message = prior ? `${c.stop}. See the [failed slot run](${prior}).` : c.stop;
        if (env.GITHUB_STEP_SUMMARY) appendFileSync(env.GITHUB_STEP_SUMMARY, `### Not deployed${c.sha ? `: ${c.sha}` : ""}\n\n${message}\n`);
        if (!prior) throw new GateError(c.stop);
        return output({ sha: c.sha, deploy: "false", notice: "", stopped: "true" });
      }
      if (c.notice && env.GITHUB_STEP_SUMMARY) {
        appendFileSync(env.GITHUB_STEP_SUMMARY, `### Awaiting approval: ${c.sha}\n\n${c.notice}\n`);
      }
      const r = authorize({ ...env, SLOT_SHA: c.sha }, isSlot ? await merger(env, c.sha) : "");
      if (c.tried && env.GITHUB_RUN_ATTEMPT === "1") return output({ sha: c.sha, deploy: "false", notice: "" });
      if (env.CANDIDATE_SHA) fail(r.deploy === "true" && r.sha === env.CANDIDATE_SHA ? [] : [`attempt ${env.GITHUB_RUN_ATTEMPT} may not deploy ${env.CANDIDATE_SHA}`]);
      return output(r);
    },
    // Says whether a slot has work before anything is built.
    plan: async () => output({
      state: await cutover(
        { ...slotOptions, config: env.HOST_CONFIG, sha: env.CANDIDATE_SHA, dryRun: true, plan: true },
        { baselineBlocked: () => output({ state: "blocked" }) },
      ),
    }),
    // A slot builds when this finds no successful run; a manual run needs one.
    find: async () => {
      const found = await qualification(env, env.CANDIDATE_SHA, fetch, SLOT_EVENTS.includes(env.GITHUB_EVENT_NAME));
      return output({ run: found?.id ?? "" });
    },
    admit: async () => output(admit(JSON.parse(readFileSync(arg, "utf8")), await buildRun(env, env.QUALIFY_RUN, fetch), { sha: env.CANDIDATE_SHA, repository: env.GITHUB_REPOSITORY })),
    cutover: async () => {
      const state = await cutover({
        ...slotOptions,
        config: env.HOST_CONFIG,
        sha: env.CANDIDATE_SHA,
        backend: env.BACKEND_REF,
        web: env.WEB_REF,
        adopt: env.ADOPT === "true",
        dryRun: env.DRY_RUN === "true",
        attempt: env.GITHUB_RUN_ATTEMPT,
        runner: env.RUNNER_NAME,
      }, { pullFailed: () => output({ state: "pull-failed" }) });
      return output({ state });
    },
    "slot-result": () => output(slotResult({
      plan: env.PLAN_STATE, planResult: env.PLAN_RESULT, deploy: env.DEPLOY_RESULT, cutoverStep: env.CUTOVER_STEP,
      verify: env.VERIFY_RESULT, cutover: env.VERIFIED_CUTOVER,
      authorize: env.AUTHORIZE_RESULT, build: env.BUILD_RESULT, state: env.DEPLOY_STATE, notice: env.APPROVAL_NOTICE,
    })),
    verify: () => cutover(
      { config: env.HOST_CONFIG, sha: env.CANDIDATE_SHA, verify: true, run: env.GITHUB_RUN_ID, deployState: env.DEPLOY_STATE },
      { served: (sha, rolledBack) => output({ served: sha, rolled_back: rolledBack }) },
    ),
  };
  try {
    if (!commands[cmd]) throw new GateError("usage: cd-deploy.mjs migrations <base>|authorize|plan|find|admit <record>|cutover|verify|slot-result");
    console.log(await commands[cmd]());
  } catch (err) {
    if (!(err instanceof GateError)) throw err;
    for (const line of err.message.split("\n")) console.error(`::error::${line}`);
    process.exit(1);
  }
}
