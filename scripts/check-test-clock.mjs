#!/usr/bin/env node
// Replay deadline fixtures after ordinary fixture dates have passed.
// Date literals only select files. Their assertions determine whether
// behavior depends on the date. Pass repository-relative test paths to
// replay specific files, including ones with relative deadlines.
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";

const replay = `
  import { startVitest } from "vitest/node";
  const context = await startVitest("test", process.argv.slice(2), {
    run: true,
    passWithNoTests: false,
    maxWorkers: 3,
    // This replay runs beside the other frontend quality processes in CI.
    testTimeout: 15_000,
    setupFiles: [process.argv[1], "../../scripts/test-clock-setup.mjs"],
  });
  await context?.close();
`;
const projects = {
  core: "@multica/vitest-setup/web-storage",
  views: "./test/setup.ts",
};
const datePattern = "[0-9]{4}-[0-9]{2}-[0-9]{2}";
const dateLiteral = new RegExp(`(?<![0-9])${datePattern}(?![0-9])`, "g");
// Keep the incident fixture in scope even after its calendar date has passed.
const firstDeadline = "2026-12-25";
const replayFloor = Date.parse("2100-01-15T12:00:00Z");
const twoDays = 2 * 24 * 60 * 60 * 1000;

function latestDeadline(path) {
  let latest = 0;
  for (const [literal] of readFileSync(path, "utf8").matchAll(dateLiteral)) {
    if (literal >= firstDeadline) latest = Math.max(latest, Date.parse(literal) || 0);
  }
  return latest;
}

const requestedPaths = process.argv.slice(2);
const scope = Object.keys(projects);
if (requestedPaths.some((path) => !scope.some((project) => path.startsWith(`packages/${project}/`)))) {
  throw new Error("Pass repository-relative test paths in packages/core or packages/views.");
}

for (const [project, setup] of Object.entries(projects)) {
  const dir = `packages/${project}/`;
  let paths = requestedPaths.filter((path) => path.startsWith(dir));
  if (requestedPaths.length === 0) {
    const grep = spawnSync("git", [
      "grep", "--untracked", "-lzE", datePattern,
      "--", `${dir}*.test.ts`, `${dir}*.test.tsx`,
    ], { encoding: "utf8", stdio: ["ignore", "pipe", "inherit"] });
    if (grep.error) throw grep.error;
    if (grep.status === 1) continue; // No matching test files.
    if (grep.status !== 0) throw new Error(`git grep failed for ${dir}: ${grep.status ?? grep.signal}`);
    paths = grep.stdout.split("\0").filter(Boolean);
  }
  let replayTime = replayFloor;
  const files = [];
  for (const path of paths) {
    const deadline = latestDeadline(path);
    if (!deadline && requestedPaths.length === 0) continue;
    replayTime = Math.max(replayTime, deadline + twoDays);
    files.push(path.slice(dir.length));
  }
  if (files.length === 0) continue;
  const args = [
    "--filter", `@multica/${project}`, "exec", process.execPath, "--input-type=module", "-e", replay, setup, ...files,
  ];
  console.log(`Replaying ${files.length} ${project} deadline test files at ${new Date(replayTime).toISOString()}.`);
  const result = spawnSync("pnpm", args, {
    stdio: "inherit",
    env: { ...process.env, TZ: "UTC", MULTICA_TEST_REPLAY_TIME: String(replayTime) },
  });
  if (result.error) throw result.error;
  if (result.status !== 0) process.exitCode = result.status ?? 1;
}
