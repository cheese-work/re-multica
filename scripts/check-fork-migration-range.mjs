#!/usr/bin/env node
// Fails when a branch adds a migration numbered inside upstream's range that
// upstream did not ship.
//
// Upstream numbers each migration one above its highest, so a fork migration
// below that ceiling can be taken by a later upstream release and collide on
// the next sync, as 951 did. Fork migrations start at
// FIRST_FORK_MIGRATION_NUMBER instead. check-migration-numbers.mjs still
// checks uniqueness against main; this adds only the range rule, so that
// upstream file stays unchanged.
//
// An upstream sync adds upstream's own migrations. Each one is accepted only
// when both its .up.sql and .down.sql exist with identical content at the same
// path somewhere in the history of --upstream, a ref fetched from upstream.
// Anything else in upstream's range fails, including an edited copy of an
// upstream file. Without --upstream every low number fails.
//
// Usage:
//   git fetch https://github.com/multica-ai/multica.git main:refs/remotes/upstream/main
//   node scripts/check-fork-migration-range.mjs [--base origin/main] [--head HEAD] [--upstream upstream/main]
//
// Exit codes: 0 clear, 1 a migration uses upstream's range, 2 the check could not run.

import { execFileSync } from "node:child_process";
import { pathToFileURL } from "node:url";

import { checkRefs, migrationNumber } from "./check-migration-numbers.mjs";

export const FIRST_FORK_MIGRATION_NUMBER = 990001;

export function findUpstreamRangeMigrations(added, shippedByUpstream) {
  return added.filter((stem) => {
    const number = migrationNumber(stem);
    return number !== null && number < FIRST_FORK_MIGRATION_NUMBER && !shippedByUpstream(stem);
  });
}

// True when both files of the migration at head match a version upstream had
// at the same path. Compares object ids only, so a blob-less clone suffices.
function upstreamShips(git, head, upstream, stem) {
  return ["up", "down"].every((direction) => {
    const path = `server/migrations/${stem}.${direction}.sql`;
    let blob;
    try {
      blob = git("rev-parse", "--verify", "--quiet", `${head}:${path}`).trim();
    } catch {
      return false;
    }
    return git("log", "-n1", "--format=%H", "--no-renames", `--find-object=${blob}`, upstream, "--", path).trim() !== "";
  });
}

function main(argv) {
  const flag = (name) => {
    const i = argv.indexOf(name);
    return i !== -1 && argv[i + 1] ? argv[i + 1] : undefined;
  };
  const base = flag("--base") ?? "origin/main";
  const head = flag("--head") ?? "HEAD";
  const upstream = flag("--upstream");
  const git = (...args) => execFileSync("git", args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });

  let inUpstreamRange;
  let added;
  try {
    ({ added } = checkRefs({ base, head }));
    if (upstream) git("rev-parse", "--verify", "--quiet", `${upstream}^{commit}`);
    inUpstreamRange = findUpstreamRangeMigrations(added, (stem) => Boolean(upstream) && upstreamShips(git, head, upstream, stem));
  } catch (error) {
    console.error(`Could not check migrations between ${base}, ${head} and ${upstream ?? "no upstream"}: ${error.stderr?.trim() || error.message}`);
    return 2;
  }
  if (inUpstreamRange.length === 0) {
    console.log(`${added.length} added migration(s) use the fork range or match upstream.`);
    return 0;
  }
  for (const stem of inUpstreamRange) {
    const message = `${stem} uses migration number ${migrationNumber(stem)} from upstream's range and is not an unchanged upstream migration; renumber it to ${FIRST_FORK_MIGRATION_NUMBER} or above, after the highest fork migration`;
    console.log(process.env.GITHUB_ACTIONS ? `::error file=server/migrations/${stem}.up.sql::${message}` : `  ${message}`);
  }
  return 1;
}

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  process.exit(main(process.argv.slice(2)));
}
