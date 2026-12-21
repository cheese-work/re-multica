#!/usr/bin/env node
// Fails when a branch adds a migration numbered inside upstream's range.
//
// Upstream numbers each migration one above its highest, so a fork migration
// below that ceiling can be taken by a later upstream release and collide on
// the next sync, as 951 did. Fork migrations start at
// FIRST_FORK_MIGRATION_NUMBER instead. check-migration-numbers.mjs still
// checks uniqueness against main; this adds only the range rule, so that
// upstream file stays unchanged.
//
// A branch that syncs upstream adds upstream's own migrations: run it with
// --allow-upstream-numbers there.
//
// Usage:
//   node scripts/check-fork-migration-range.mjs [--base origin/main] [--head HEAD] [--allow-upstream-numbers]
//
// Exit codes: 0 clear, 1 a migration uses upstream's range, 2 the check could not run.

import { pathToFileURL } from "node:url";

import { checkRefs, migrationNumber } from "./check-migration-numbers.mjs";

export const FIRST_FORK_MIGRATION_NUMBER = 990001;

export function findUpstreamRangeMigrations(added) {
  return added.filter((stem) => {
    const number = migrationNumber(stem);
    return number !== null && number < FIRST_FORK_MIGRATION_NUMBER;
  });
}

function main(argv) {
  if (argv.includes("--allow-upstream-numbers")) {
    console.log("Upstream migration numbers are allowed for this sync.");
    return 0;
  }
  const flag = (name) => {
    const i = argv.indexOf(name);
    return i !== -1 && argv[i + 1] ? argv[i + 1] : undefined;
  };
  const base = flag("--base") ?? "origin/main";
  const head = flag("--head") ?? "HEAD";

  let added;
  try {
    ({ added } = checkRefs({ base, head }));
  } catch (error) {
    console.error(`Could not compare migrations between ${base} and ${head}: ${error.stderr?.trim() || error.message}`);
    return 2;
  }
  const inUpstreamRange = findUpstreamRangeMigrations(added);
  if (inUpstreamRange.length === 0) {
    console.log(`${added.length} added migration(s) use the fork range.`);
    return 0;
  }
  for (const stem of inUpstreamRange) {
    const message = `${stem} uses migration number ${migrationNumber(stem)} from upstream's range; renumber it to ${FIRST_FORK_MIGRATION_NUMBER} or above, after the highest fork migration`;
    console.log(process.env.GITHUB_ACTIONS ? `::error file=server/migrations/${stem}.up.sql::${message}` : `  ${message}`);
  }
  return 1;
}

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  process.exit(main(process.argv.slice(2)));
}
