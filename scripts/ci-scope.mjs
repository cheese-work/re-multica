#!/usr/bin/env node
// Path filtering and aggregate gates share this fail-closed decision contract.
import { execFileSync } from "node:child_process";
import { appendFileSync, readFileSync, realpathSync } from "node:fs";
import { matchesGlob } from "node:path";
import { fileURLToPath } from "node:url";

export const filters = JSON.parse(
  readFileSync(new URL("../.github/ci-paths.json", import.meta.url), "utf8"),
);

// Non-server paths (daemon, CLI, backfill tools, testutil) excluded from
// browser E2E for exact PR and last-green/main diffs. Verified against
// `go list -deps ./cmd/server ./cmd/migrate` by server/internal/extension/e2e_scope_test.go.
export const e2ePrExcludes = JSON.parse(
  readFileSync(new URL("../.github/ci-e2e-exclude.json", import.meta.url), "utf8"),
);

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
    const out = execFileSync("git", ["diff", "--name-only", "--no-renames", base, "HEAD"], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
    });
    const files = out.split("\n").map((line) => line.trim()).filter(Boolean);
    return files.length > 0 ? files : null;
  } catch {
    return null;
  }
}

export function checkGate(needs, jobScopes) {
  if (needs.changes?.result !== "success") {
    throw new Error("Path filtering did not succeed");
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
      case "decide": {
        const changedFiles = readChangedFiles(process.env.EVENT_NAME);
        const outputs = decideScopes(
          process.env.EVENT_NAME,
          JSON.parse(process.env.FILTER_RESULTS),
          changedFiles,
          process.env.NO_BASELINE === "true",
        );
        appendFileSync(process.env.GITHUB_OUTPUT,
          Object.entries(outputs).map(([key, value]) => `${key}=${value}\n`).join(""));
        break;
      }
      case "gate":
        checkGate(JSON.parse(process.env.NEEDS_JSON), JSON.parse(process.env.JOB_SCOPES));
        console.log("All selected CI jobs succeeded; only unselected jobs were skipped.");
        break;
      default:
        throw new Error("Usage: node scripts/ci-scope.mjs decide|gate");
    }
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
