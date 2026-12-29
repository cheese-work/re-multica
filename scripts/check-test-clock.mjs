#!/usr/bin/env node
// Replay deadline fixtures after ordinary fixture dates have passed.
// The patterns only select files. Their assertions determine whether
// behavior depends on the date. Pass repository-relative test paths to
// replay specific files, including ones with relative deadlines.
import { spawnSync } from "node:child_process";

const replay = `
  import { startVitest } from "vitest/node";
  const context = await startVitest("test", process.argv.slice(2), {
    run: true,
    passWithNoTests: false,
    maxWorkers: 3,
    setupFiles: [process.argv[1], "../../scripts/test-clock-setup.mjs"],
  });
  await context?.close();
`;
const projects = {
  core: "@multica/vitest-setup/web-storage",
  views: "./test/setup.ts",
};
const date = "[0-9]{4}-[0-9]{2}-[0-9]{2}";
const deadline = [
  "snoozed_until", "expires_at", "expiresAt", "reset_at", "next_fire_at", "waiting_until",
  "trial_ends_at", "snapshot_expires_at", "next_run_at", "checkin_next_at", "until",
].join("|");
const deadlineDate = `\\b(${deadline})["']? *(:|=)[^,;]*${date}`;
const clock = "Date\\.now\\(\\)|new Date\\(\\)";
const directClock = `(${clock}).*${date}|${date}.*(${clock})`;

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
      "grep", "--untracked", "-lzE", `${deadlineDate}|${directClock}`,
      "--", `${dir}*.test.ts`, `${dir}*.test.tsx`,
    ], { encoding: "utf8", stdio: ["ignore", "pipe", "inherit"] });
    if (grep.error) throw grep.error;
    if (grep.status === 1) continue; // No matching test files.
    if (grep.status !== 0) throw new Error(`git grep failed for ${dir}: ${grep.status ?? grep.signal}`);
    paths = grep.stdout.split("\0").filter(Boolean);
  }
  if (paths.length === 0) continue;
  const files = paths.map((path) => path.slice(dir.length));
  const args = [
    "--filter", `@multica/${project}`, "exec", process.execPath, "--input-type=module", "-e", replay, setup, ...files,
  ];
  console.log(`Replaying ${files.length} ${project} deadline test files with a later clock.`);
  const result = spawnSync("pnpm", args, { stdio: "inherit", env: { ...process.env, TZ: "UTC" } });
  if (result.error) throw result.error;
  if (result.status !== 0) process.exitCode = result.status ?? 1;
}
