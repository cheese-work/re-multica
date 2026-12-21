import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

import { FIRST_FORK_MIGRATION_NUMBER, findUpstreamRangeMigrations } from "./check-fork-migration-range.mjs";

const script = fileURLToPath(new URL("./check-fork-migration-range.mjs", import.meta.url));

test("added migrations below the fork range are reported unless upstream ships them", () => {
  assert.equal(FIRST_FORK_MIGRATION_NUMBER, 990001);
  const added = ["951_upstream", "952_fork", "990000_last_upstream_slot", "990001_fork", "notes"];
  assert.deepEqual(findUpstreamRangeMigrations(added, () => false), ["951_upstream", "952_fork", "990000_last_upstream_slot"]);
  assert.deepEqual(findUpstreamRangeMigrations(added, (stem) => stem === "951_upstream"), ["952_fork", "990000_last_upstream_slot"]);
});

function repo(t, name) {
  const dir = mkdtempSync(join(tmpdir(), `fork-migration-range-${name}-`));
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
  mkdirSync(migrations, { recursive: true });
  const write = (stem, body = `-- ${stem}\n`) => {
    writeFileSync(join(migrations, `${stem}.up.sql`), body);
    writeFileSync(join(migrations, `${stem}.down.sql`), body);
  };
  const commit = (message) => {
    git("add", "-A");
    git("commit", "-q", "-m", message);
  };
  const run = (...args) => spawnSync("node", [script, ...args], { cwd: dir, env, encoding: "utf8" });
  git("init", "-q", "-b", "main");
  return { dir, git, migrations, write, commit, run };
}

test("the CLI accepts upstream's own migrations in a sync and refuses fork ones in upstream's range", (t) => {
  const upstream = repo(t, "upstream");
  upstream.write("950_upstream");
  upstream.commit("upstream base");

  const fork = repo(t, "fork");
  fork.git("fetch", "-q", upstream.dir, "main:refs/remotes/upstream/main");
  fork.git("reset", "-q", "--hard", "upstream/main");
  assert.equal(fork.run("--base", "main", "--upstream", "upstream/main").status, 0, "a branch that adds no migration is clear");

  upstream.write("951_upstream_index", "CREATE INDEX x;\n");
  upstream.commit("upstream adds 951");
  upstream.write("951_upstream_index", "CREATE INDEX x; -- revised later upstream\n");
  upstream.commit("upstream revises 951");
  fork.git("fetch", "-q", upstream.dir, "+main:refs/remotes/upstream/main");

  // A sync of the earlier upstream revision carries 951 as upstream first shipped it.
  fork.git("checkout", "-q", "-b", "sync", "upstream/main~1");
  assert.equal(fork.run("--base", "main", "--upstream", "upstream/main").status, 0, "a sync of upstream's own migration is clear");
  assert.equal(fork.run("--base", "main").status, 1, "without an upstream reference the sync fails closed");

  fork.write("952_fork");
  fork.commit("fork migration hidden in the sync");
  const mixed = fork.run("--base", "main", "--upstream", "upstream/main");
  assert.equal(mixed.status, 1);
  assert.match(mixed.stdout, /952_fork uses migration number 952 from upstream's range/);
  assert.doesNotMatch(mixed.stdout, /951_upstream_index/);

  fork.git("checkout", "-q", "-b", "tampered", "upstream/main~1");
  writeFileSync(join(fork.migrations, "951_upstream_index.down.sql"), "DROP TABLE agent;\n");
  fork.commit("edited copy of an upstream migration");
  const tampered = fork.run("--base", "main", "--upstream", "upstream/main");
  assert.equal(tampered.status, 1);
  assert.match(tampered.stdout, /951_upstream_index uses migration number 951 from upstream's range/);

  fork.git("checkout", "-q", "-b", "feature", "main");
  fork.write("951_feature");
  fork.commit("fork migration in upstream's range");
  const refused = fork.run("--base", "main", "--upstream", "upstream/main");
  assert.equal(refused.status, 1);
  assert.match(refused.stdout, /951_feature uses migration number 951 from upstream's range and is not an unchanged upstream migration; renumber it to 990001 or above/);
  for (const direction of ["up", "down"]) {
    renameSync(join(fork.migrations, `951_feature.${direction}.sql`), join(fork.migrations, `990001_feature.${direction}.sql`));
  }
  fork.commit("renumber into the fork range");
  assert.equal(fork.run("--base", "main", "--upstream", "upstream/main").status, 0);

  assert.equal(fork.run("--base", "missing-ref").status, 2);
  assert.equal(fork.run("--base", "main", "--upstream", "missing-ref").status, 2);
});
