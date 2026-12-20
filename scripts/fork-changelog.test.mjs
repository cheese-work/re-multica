import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";

import { buildChangelog, forkPin, parseLog, repositoryUrl } from "./fork-changelog.mjs";

const sha = (c) => c.repeat(40);

// One record as `git log --first-parent --diff-merges=first-parent --shortstat`
// prints it with LOG_FORMAT: fields split by \x1f, records opened by \x1e, the
// shortstat line after the last field.
const record = ({ id, parents, date, subject, body = "", stat = "" }) =>
  `\x1e${sha(id)}\x1f${parents.map(sha).join(" ")}\x1f${date}\x1f${subject}\x1f${body}\x1f\n${stat ? ` ${stat}\n` : ""}`;

// Newest first, as git prints it.
const LOG = [
  record({
    id: "e",
    parents: ["d"],
    date: "2026-12-20T22:28:58+07:00",
    subject: "revert(issues): revert #12 (RC-99) and #7 (RC-97) for a releasable main (RC-228) [squash] (#27)",
    stat: "9 files changed, 12 insertions(+), 340 deletions(-)",
  }),
  record({
    id: "d",
    parents: ["c", "9"],
    date: "2026-12-20T14:37:07+07:00",
    subject: "Merge pull request #17 from example/sync-branch",
    body: "[merge] sync upstream v0.17.0 into main (RC-175)\n",
    stat: "1200 files changed, 30000 insertions(+), 9000 deletions(-)",
  }),
  record({
    id: "c",
    parents: ["b", "8"],
    date: "2026-12-20T01:30:12+07:00",
    subject: "Merge pull request #11 from example/perf-guard",
    body: "test(perf): guard issue reads and board rendering against data growth (RC-122)\n",
    stat: "1 file changed, 1 insertion(+)",
  }),
  record({
    id: "b",
    parents: ["a"],
    date: "2026-12-19T07:54:29+07:00",
    subject: "docs(fork): add FORK-FEATURES ledger with retirement tests (RC-85) (#2)",
    stat: "2 files changed, 40 insertions(+)",
  }),
].join("");

test("parses first-parent records with their subject, body and shortstat", () => {
  const commits = parseLog(LOG);
  assert.equal(commits.length, 4);
  assert.deepEqual(commits[1], {
    sha: sha("d"),
    parents: [sha("c"), sha("9")],
    date: "2026-12-20T14:37:07+07:00",
    subject: "Merge pull request #17 from example/sync-branch",
    body: "[merge] sync upstream v0.17.0 into main (RC-175)",
    stats: { files: 1200, insertions: 30000, deletions: 9000 },
  });
  assert.deepEqual(commits[2].stats, { files: 1, insertions: 1, deletions: 0 });
});

test("splits upstream syncs from fork deltas, newest first, with links and versions", () => {
  const log = buildChangelog(parseLog(LOG), {
    baseRelease: "0.16.1",
    releaseAt: (s) => (s === sha("d") ? "0.17.0" : assert.fail(`release read for a fork delta ${s}`)),
    repository: "https://github.com/example/fork",
  });
  assert.equal(log.schema, 1);
  assert.deepEqual(log.head, { sha: sha("e"), version: "0.17.0-20261220-2228" });
  assert.deepEqual(log.counts, { upstream: 1, fork: 3 });
  assert.deepEqual(
    log.entries.map((e) => [e.kind, e.version, e.title, e.pr, e.issues]),
    [
      ["fork", "0.17.0-20261220-2228", "revert(issues): revert #12 (RC-99) and #7 (RC-97) for a releasable main (RC-228)", 27, ["RC-99", "RC-97", "RC-228"]],
      ["upstream", "0.17.0-20261220-1437", "sync upstream v0.17.0 into main (RC-175)", 17, ["RC-175"]],
      ["fork", "0.16.1-20261220-0130", "test(perf): guard issue reads and board rendering against data growth (RC-122)", 11, ["RC-122"]],
      ["fork", "0.16.1-20261219-0754", "docs(fork): add FORK-FEATURES ledger with retirement tests (RC-85)", 2, ["RC-85"]],
    ],
  );
  assert.equal(log.entries[0].url, "https://github.com/example/fork/pull/27");
  assert.deepEqual(log.entries[1].stats, { files: 1200, insertions: 30000, deletions: 9000 });
});

test("links a commit without a PR number to the commit itself", () => {
  const log = buildChangelog(
    parseLog(record({ id: "f", parents: ["e"], date: "2026-12-21T00:15:00+07:00", subject: "chore: direct push" })),
    { baseRelease: "0.17.0", releaseAt: () => assert.fail("no sync"), repository: "https://github.com/example/fork" },
  );
  assert.equal(log.entries[0].pr, null);
  assert.equal(log.entries[0].url, `https://github.com/example/fork/commit/${sha("f")}`);
});

test("reads the fork pin from the ledger and refuses a ledger without one", () => {
  assert.equal(forkPin("- Fork `main` pin: `" + sha("a") + "`. It is an ancestor"), sha("a"));
  assert.throws(() => forkPin("# Fork features\n"), /no fork `main` pin/);
});

test("normalizes the origin remote to a browsable repository URL", () => {
  assert.equal(repositoryUrl("https://github.com/example/fork.git"), "https://github.com/example/fork");
  assert.equal(repositoryUrl("git@github.com:example/fork.git"), "https://github.com/example/fork");
  assert.equal(repositoryUrl("https://github.com/example/fork"), "https://github.com/example/fork");
  assert.equal(repositoryUrl("ssh://git@github.com/example/fork.git"), "https://github.com/example/fork");
});

// A CI or agent checkout often embeds a token in origin. The JSON is rendered on
// a public page, so no form of credential may survive into a link.
test("never keeps credentials from the origin remote", () => {
  for (const remote of [
    "https://x-access-token:s3cr3t@github.com/example/fork.git",
    "https://s3cr3t@github.com/example/fork",
    "https://user:s3cr3t@github.com:443/example/fork.git",
  ]) {
    assert.equal(repositoryUrl(remote), "https://github.com/example/fork", remote);
  }
  assert.throws(() => repositoryUrl("file:///srv/s3cr3t/fork.git"), /not a browsable repository/);
  assert.throws(() => repositoryUrl("https://github.com/only-owner"), /not a browsable repository/);
});

test("links issue keys through a configured https template only", () => {
  const commits = parseLog(record({ id: "f", parents: ["e"], date: "2026-12-21T00:15:00+07:00", subject: "fix: thing (RC-7) (#3)" }));
  const opts = { baseRelease: "0.17.0", releaseAt: () => "", repository: "https://github.com/example/fork" };
  assert.equal(buildChangelog(commits, opts).issue_url, null);
  assert.equal(buildChangelog(commits, { ...opts, issueUrl: "https://tracker.example/i/{key}" }).issue_url, "https://tracker.example/i/{key}");
  assert.throws(() => buildChangelog(commits, { ...opts, issueUrl: "https://u:p@tracker.example/{key}" }), /issue URL/);
  assert.throws(() => buildChangelog(commits, { ...opts, issueUrl: "javascript:alert(1)//{key}" }), /issue URL/);
});

// The CLI runs against a throwaway repository: CI clones are shallow and do
// not hold the real fork pin.
test("the CLI writes the changelog of a checkout and skips with a warning outside git", () => {
  const script = join(process.cwd(), "scripts/fork-changelog.mjs");
  const repo = mkdtempSync(join(tmpdir(), "fork-changelog-"));
  const git = (...args) => execFileSync("git", ["-c", "user.name=t", "-c", "user.email=t@example.com", ...args], { cwd: repo, encoding: "utf8" }).trim();
  const commit = (file, text, msg, date) => {
    mkdirSync(join(repo, dirname(file)), { recursive: true });
    writeFileSync(join(repo, file), text);
    git("add", "-A");
    execFileSync("git", ["-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", msg], {
      cwd: repo,
      env: { ...process.env, GIT_COMMITTER_DATE: date, GIT_AUTHOR_DATE: date },
    });
  };
  git("init", "-q", "-b", "main");
  git("remote", "add", "origin", "https://x-access-token:s3cr3t@github.com/example/fork.git");
  commit("apps/web/package.json", '{"version":"0.16.1"}', "upstream work (#12900)", "2026-12-17T03:13:46Z");
  const pin = git("rev-parse", "HEAD");
  commit("FORK-FEATURES.md", "- Fork `main` pin: `" + pin + "`.\n", "docs(fork): add ledger (RC-85) (#2)", "2026-12-19T00:54:29Z");

  const out = join(repo, "out", "log.json");
  execFileSync("node", [script, "--out", out], { cwd: repo });
  assert.doesNotMatch(readFileSync(out, "utf8"), /s3cr3t|x-access-token/);
  const log = JSON.parse(readFileSync(out, "utf8"));
  assert.deepEqual(log.head, { sha: git("rev-parse", "HEAD"), version: "0.16.1-20261219-0754" });
  assert.equal(log.base, pin);
  assert.deepEqual(
    log.entries.map((e) => [e.kind, e.title, e.url, e.stats]),
    [["fork", "docs(fork): add ledger (RC-85)", "https://github.com/example/fork/pull/2", { files: 1, insertions: 1, deletions: 0 }]],
  );

  // A skipped run must not leave an earlier build's changelog to be shown as this build's.
  const empty = mkdtempSync(join(tmpdir(), "fork-changelog-nogit-"));
  writeFileSync(join(empty, "log.json"), readFileSync(out));
  const run = spawnSync("node", [script, "--out", join(empty, "log.json"), "--optional"], {
    cwd: empty,
    encoding: "utf8",
    env: { ...process.env, GIT_CEILING_DIRECTORIES: tmpdir() },
  });
  assert.equal(run.status, 0);
  assert.match(run.stderr, /fork-changelog: skipped/);
  assert.equal(existsSync(join(empty, "log.json")), false);
  assert.notEqual(spawnSync("node", [script, "--out", join(empty, "log.json")], { cwd: empty, env: { ...process.env, GIT_CEILING_DIRECTORIES: tmpdir() } }).status, 0);
});

// Docker contexts exclude .git and scripts/, so the image build cannot make the
// changelog itself: the recipe regenerates it from full history first (clearing
// any earlier copy), and both images get the same fork version.
test("selfhost image builds regenerate the changelog first and stamp both images alike", () => {
  const plan = execFileSync("make", ["-n", "selfhost-build-start", "VERSION=0.17.0-20261221-0040"], { encoding: "utf8" });
  const clear = plan.indexOf("rm -f apps/web/.generated/fork-changelog.json");
  const generate = plan.indexOf("node scripts/fork-changelog.mjs --out apps/web/.generated/fork-changelog.json");
  const build = plan.indexOf("docker-compose.selfhost.build.yml up -d --build");
  assert.ok(clear >= 0 && clear < generate && generate < build, plan);
  const compose = readFileSync("docker-compose.selfhost.build.yml", "utf8");
  assert.match(compose, /backend:[\s\S]*?VERSION: \$\{VERSION:-dev\}/);
  assert.match(compose, /frontend:[\s\S]*?NEXT_PUBLIC_APP_VERSION: \$\{VERSION:-dev\}/);
});
