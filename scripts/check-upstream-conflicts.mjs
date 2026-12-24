#!/usr/bin/env node
// Fails when a branch makes the next upstream sync harder: it merges upstream
// into the branch's starting point and into its head (in memory, no checkout)
// and reports every file whose number of conflicts grew. Conflicts the base
// already had are not blamed on the branch.
//
// Usual fix: move fork code into its own file and keep the edit to the upstream
// file to a line or two. When a conflict is worth it, say why in a commit
// trailer on the branch: `Upstream-Conflict: <reason>`.
//
// Usage:
//   git fetch https://github.com/multica-ai/multica.git +main:refs/remotes/upstream/main
//   node scripts/check-upstream-conflicts.mjs [--base origin/main] [--head HEAD] [--upstream upstream/main]
//
// Exit codes: 0 clear, 1 new conflicts, 2 the check could not run.

import { spawnSync } from "node:child_process";
import { parseArgs } from "node:util";

function git(args, allowed = [0]) {
  const r = spawnSync("git", args, { encoding: "utf8", maxBuffer: 1 << 28 });
  if (r.error || !allowed.includes(r.status)) throw new Error(r.error?.message ?? r.stderr.trim());
  return r.stdout;
}

// Map of conflicted path -> number of conflict blocks. A conflict without
// markers (deleted, renamed, binary) counts as one.
function conflicts(ref, upstream) {
  // merge-tree exits 1 when there are conflicts.
  const [tree, ...paths] = git(["merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", ref, upstream], [0, 1])
    .split("\0").filter(Boolean);
  return new Map(paths.map((path) => {
    const merged = git(["grep", "-c", "^<<<<<<< ", tree, "--", `:(literal)${path}`], [0, 1]).trim();
    return [path, Number(merged.split(":").pop()) || 1];
  }));
}

try {
  const { values } = parseArgs({
    options: {
      base: { type: "string", default: "origin/main" },
      head: { type: "string", default: "HEAD" },
      upstream: { type: "string", default: "upstream/main" },
    },
  });
  const { head, upstream } = values;
  // merge-tree exits 1 for an unknown ref too, which would read as "no conflicts".
  git(["rev-parse", "--verify", "--quiet", `${upstream}^{commit}`]);
  const start = git(["merge-base", values.base, head]).trim();
  const before = conflicts(start, upstream);
  const grown = [...conflicts(head, upstream)].filter(([path, n]) => n > (before.get(path) ?? 0));
  const reason = git(["log", "--format=%(trailers:key=Upstream-Conflict,valueonly)", `${start}..${head}`]).trim();

  for (const [path, n] of grown) {
    const message = `${path}: ${n} conflict(s) with upstream, ${before.get(path) ?? 0} before this branch`;
    const level = reason ? "warning" : "error";
    console.log(process.env.GITHUB_ACTIONS ? `::${level} file=${path}::${message}` : `  ${message}`);
  }
  if (grown.length === 0) console.log(`No new conflicts with upstream (${before.size} file(s) already conflicted).`);
  else if (reason) console.log(`Accepted by Upstream-Conflict: ${reason}`);
  else console.log("Move fork code into its own file, or explain with an `Upstream-Conflict: <reason>` commit trailer.");
  process.exitCode = grown.length > 0 && !reason ? 1 : 0;
} catch (error) {
  console.error(`Could not compare with upstream: ${error.message || "unknown upstream ref, fetch it first"}`);
  process.exitCode = 2;
}
