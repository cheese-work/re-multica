import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

import { FIRST_FORK_MIGRATION_NUMBER, findUpstreamRangeMigrations } from "./check-fork-migration-range.mjs";

const script = fileURLToPath(new URL("./check-fork-migration-range.mjs", import.meta.url));

test("only added migrations below the fork range are reported", () => {
  assert.equal(FIRST_FORK_MIGRATION_NUMBER, 990001);
  assert.deepEqual(
    findUpstreamRangeMigrations(["951_agent_config_proposal", "990000_last_upstream_slot", "990001_fork", "990002_fork", "notes"]),
    ["951_agent_config_proposal", "990000_last_upstream_slot"],
  );
});

test("the CLI refuses an upstream-range number until it moves to the fork range", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "fork-migration-range-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const env = {
    ...process.env,
    GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_AUTHOR_NAME: "CI test", GIT_AUTHOR_EMAIL: "ci@example.invalid",
    GIT_COMMITTER_NAME: "CI test", GIT_COMMITTER_EMAIL: "ci@example.invalid",
  };
  delete env.GITHUB_ACTIONS;
  const git = (...args) => execFileSync("git", args, { cwd: dir, env, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
  const migrations = join(dir, "server", "migrations");
  const addMigration = (stem) => {
    writeFileSync(join(migrations, `${stem}.up.sql`), `-- ${stem}\n`);
    writeFileSync(join(migrations, `${stem}.down.sql`), `-- ${stem}\n`);
  };
  const run = (...args) => spawnSync("node", [script, ...args], { cwd: dir, env, encoding: "utf8" });

  mkdirSync(migrations, { recursive: true });
  git("init", "-b", "main");
  addMigration("950_upstream");
  git("add", ".");
  git("commit", "-m", "base");
  assert.equal(run("--base", "main").status, 0, "a branch that adds no migration is clear");

  git("checkout", "-b", "feature");
  addMigration("951_feature");
  git("add", ".");
  git("commit", "-m", "fork migration in upstream's range");
  const refused = run("--base", "main");
  assert.equal(refused.status, 1);
  assert.match(refused.stdout, /951_feature uses migration number 951 from upstream's range; renumber it to 990001 or above/);
  assert.equal(run("--base", "main", "--allow-upstream-numbers").status, 0, "an upstream sync can opt out");

  for (const direction of ["up", "down"]) {
    renameSync(join(migrations, `951_feature.${direction}.sql`), join(migrations, `990001_feature.${direction}.sql`));
  }
  git("add", "-A");
  git("commit", "-m", "renumber into the fork range");
  assert.equal(run("--base", "main").status, 0);

  assert.equal(run("--base", "missing-ref").status, 2);
});
