#!/usr/bin/env node
// Path filtering and aggregate gates share this fail-closed decision contract.
import { execFileSync } from "node:child_process";
import { appendFileSync, readFileSync, realpathSync } from "node:fs";
import { matchesGlob } from "node:path";
import { fileURLToPath } from "node:url";
import { setTimeout as delay } from "node:timers/promises";

export const filters = JSON.parse(
  readFileSync(new URL("../.github/ci-paths.json", import.meta.url), "utf8"),
);

// Non-server paths (daemon, CLI, backfill tools, testutil) excluded from
// browser E2E for exact PR and last-green/main diffs. Verified against
// `go list -deps ./cmd/server ./cmd/migrate` by server/internal/extension/e2e_scope_test.go.
export const e2ePrExcludes = JSON.parse(
  readFileSync(new URL("../.github/ci-e2e-exclude.json", import.meta.url), "utf8"),
);

const SHA = /^[0-9a-f]{40}$/;
const RUNS_PER_PAGE = 100;
const MAIN_PUSH_RUNS = `actions/workflows/ci.yml/runs?branch=main&event=push&status=success&per_page=${RUNS_PER_PAGE}`;
const BATCH_PERIOD_MS = 120 * 60_000;
// The deploy slots are at 07:17, 15:17 and 23:17 UTC. Close the last
// batch before each slot 45 minutes early to give CI time to finish.
const BATCH_OFFSET_MS = 32 * 60_000;

export async function latestGreenMain(request, cutoff = Infinity) {
  // GitHub returns up to 1,000 runs for a filtered workflow run search.
  for (let page = 1; page <= 1000 / RUNS_PER_PAGE; page++) {
    const path = page === 1 ? MAIN_PUSH_RUNS : `${MAIN_PUSH_RUNS}&page=${page}`;
    const { workflow_runs: runs } = await request(path);
    const eligible = runs.filter((run) => SHA.test(run.head_sha) && Date.parse(run.updated_at) <= cutoff);
    for (const run of eligible.sort((a, b) => b.run_number - a.run_number)) {
      // A failed-job rerun reuses successful jobs from earlier attempts. Take
      // the latest result for each gate from this run and this exact commit.
      const pending = new Set(["backend", "frontend"]);
      for (let attempt = run.run_attempt; attempt > 0 && pending.size; attempt--) {
        const { jobs } = await request(`actions/runs/${run.id}/attempts/${attempt}/jobs?per_page=100`);
        for (const job of jobs) {
          if (!pending.has(job.name)) continue;
          if (job.head_sha !== run.head_sha || job.conclusion !== "success") break;
          pending.delete(job.name);
        }
        if (jobs.some((job) => pending.has(job.name))) break;
      }
      if (!pending.size) return run;
    }
    if (runs.length < RUNS_PER_PAGE) return;
  }
}

export async function prepareMain({ sha, runId }, request, wait = delay, now = Date.now) {
  const { created_at } = await request(`actions/runs/${runId}`);
  const created = Date.parse(created_at);
  if (!Number.isFinite(created)) throw new Error("Missing GitHub push run creation time");
  const deadline = Math.ceil((created - BATCH_OFFSET_MS) / BATCH_PERIOD_MS) * BATCH_PERIOD_MS + BATCH_OFFSET_MS;
  const cutoff = new Date(deadline).toISOString().replace(".000", "");
  const isNewest = async () => {
    // Use the same cutoff for all queued pushes. A push just after the
    // cutoff belongs to the next batch, even if the runner starts late.
    const { workflow_runs: [newest] } = await request(
      `actions/workflows/ci.yml/runs?branch=main&event=push&per_page=1&created=${encodeURIComponent(`<=${cutoff}`)}`,
    );
    if (!newest) throw new Error(`No main push found at batch cutoff ${cutoff}`);
    return newest.id === Number(runId) && newest.head_sha === sha;
  };
  if (!await isNewest()) return { deferred: "true", sha: "" };
  const remaining = deadline - now();
  if (remaining > 0) {
    console.log(`Waiting for the main batch cutoff at ${cutoff}`);
    await wait(remaining);
    if (!await isNewest()) return { deferred: "true", sha: "" };
  }
  return { deferred: "false", sha: (await latestGreenMain(request))?.head_sha ?? "" };
}

function writeOutputs(outputs) {
  appendFileSync(process.env.GITHUB_OUTPUT,
    Object.entries(outputs).map(([key, value]) => `${key}=${value}\n`).join(""));
}

export function decideScopes(event, filtered, changedFiles = null, noBaseline = false) {
  const full = event === "schedule" || event === "workflow_dispatch";
  // noBaseline: a main push with no green run to compare against.
  const allScopes = full || event === "merge_group" || noBaseline;
  if (!allScopes && event !== "push" && event !== "pull_request") {
    throw new Error(`Unsupported CI event: ${event}`);
  }
  const outputs = { full: String(full) };
  for (const scope of Object.keys(filters)) {
    if (!allScopes && filtered[scope] !== "true" && filtered[scope] !== "false") {
      throw new Error(`Missing or invalid path-filter result: ${scope}`);
    }
    outputs[scope] = allScopes ? "true" : filtered[scope];
  }
  // Narrow E2E only when we have the exact validated diff and every
  // changed file matching `e2e` lives under an excluded non-server directory.
  // Any missing/empty list fails closed to `filtered.e2e`. Merge queue,
  // scheduled/manual runs and pushes without a green baseline stay full.
  if (!allScopes && (event === "pull_request" || event === "push") && outputs.e2e === "true" && Array.isArray(changedFiles) && changedFiles.length > 0) {
    const remaining = changedFiles.filter(
      (file) => !e2ePrExcludes.some((pattern) => matchesGlob(file, pattern)),
    );
    const triggersE2E = remaining.some(
      (file) => filters.e2e.some((pattern) => matchesGlob(file, pattern)),
    );
    if (!triggersE2E) {
      outputs.e2e = "false";
    }
  }
  // Product builds already install dependencies and run the shared checks.
  // Only allocate a separate runner when quality is the sole frontend work.
  outputs.quality_only = String(outputs.quality === "true" && outputs.frontend === "false");
  return outputs;
}

function readChangedFiles(event) {
  try {
    const base = event === "pull_request" ? "HEAD^1" : process.env.PUSH_BASE_SHA;
    if (event !== "pull_request" && (event !== "push" || !/^[a-f0-9]{40}$/.test(base ?? ""))) return null;
    // Both sides of a rename matter: moving server code into an excluded
    // directory must still exercise E2E for its removed server path.
    const out = execFileSync("git", ["diff", "--name-only", "-z", "--no-renames", base, "HEAD"], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
    });
    const files = out.split("\0").filter(Boolean);
    return files.length > 0 ? files : null;
  } catch {
    return null;
  }
}

export function checkGate(needs, jobScopes) {
  if (needs.changes?.result !== "success") {
    throw new Error("Path filtering did not succeed");
  }
  if (needs.changes.outputs?.draft_ci === "true") {
    throw new Error("Draft CI is advisory. Add codex-review or mark the PR ready to run merge checks.");
  }
  for (const [job, scope] of Object.entries(jobScopes)) {
    const selected = needs.changes.outputs?.[scope];
    if (selected !== "true" && selected !== "false") {
      throw new Error(`Missing or invalid scope: ${scope}`);
    }
    const expected = selected === "true" ? "success" : "skipped";
    if (needs[job]?.result !== expected) {
      throw new Error(`${job}: expected ${expected}, got ${needs[job]?.result ?? "missing"}`);
    }
  }
  // A newly added dependency must have a declared scope before the gate can pass.
  for (const job of Object.keys(needs)) {
    if (job !== "changes" && !Object.hasOwn(jobScopes, job)) {
      throw new Error(`Unchecked dependency: ${job}`);
    }
  }
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  try {
    switch (process.argv[2]) {
      case "prepare-main": {
        const { GH_TOKEN, GITHUB_API_URL, GITHUB_REPOSITORY, GITHUB_RUN_ID, GITHUB_SHA } = process.env;
        const request = async (path) => {
          const response = await fetch(`${GITHUB_API_URL}/repos/${GITHUB_REPOSITORY}/${path}`, {
            headers: { authorization: `Bearer ${GH_TOKEN}`, accept: "application/vnd.github+json" },
            signal: AbortSignal.timeout(30_000),
          });
          if (!response.ok) throw new Error(`GitHub API ${path} failed with HTTP ${response.status}`);
          return response.json();
        };
        writeOutputs(await prepareMain({ sha: GITHUB_SHA, runId: GITHUB_RUN_ID }, request));
        break;
      }
      case "decide": {
        const changedFiles = readChangedFiles(process.env.EVENT_NAME);
        const outputs = decideScopes(
          process.env.EVENT_NAME,
          JSON.parse(process.env.FILTER_RESULTS),
          changedFiles,
          process.env.NO_BASELINE === "true",
        );
        writeOutputs(outputs);
        break;
      }
      case "gate":
        checkGate(JSON.parse(process.env.NEEDS_JSON), JSON.parse(process.env.JOB_SCOPES));
        console.log("All selected CI jobs succeeded; only unselected jobs were skipped.");
        break;
      default:
        throw new Error("Usage: node scripts/ci-scope.mjs prepare-main|decide|gate");
    }
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
