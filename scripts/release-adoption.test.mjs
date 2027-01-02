import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";

import { eligibilityReport } from "./release-adoption.mjs";

const repository = "cheese-work/re-multica";
const repoUrl = `https://github.com/${repository}`;
const target = { workspace: "test-workspace", agent: "test-agent" };
const realPrevious = "f5291c58407035166c0ed09dbcf3d9a222d2a839";
const realServed = "b4ac575a057f09f7b281de74731733915f8c8d9e";
const deploy = (sha, id, run, created_at) => ({
  sha, id, environment: "live", success: { state: "success", created_at, log_url: `${repoUrl}/actions/runs/${run}` },
});
const snapshot = (previous, served) => ({
  repository, target, pulls: [], pullsComplete: true, releaseIssue: "RC-1461",
  previous: deploy(previous, "1", "100", "2026-12-31T01:00:00Z"),
  served: deploy(served, "2", "200", "2027-01-01T01:00:00Z"),
});
const observation = (revision, flag = "on", rights = "allowed") => ({
  ...target, revision, flag, rights, evidence: "Synthetic capability check for this agent and release",
});

function history(t) {
  const cwd = mkdtempSync(join(tmpdir(), "release-adoption-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const git = (...args) => execFileSync("git", ["-C", cwd, ...args], {
    encoding: "utf8", stdio: ["ignore", "pipe", "pipe"],
    env: { ...process.env, GIT_AUTHOR_NAME: "Fixture", GIT_AUTHOR_EMAIL: "fixture@example.test",
      GIT_COMMITTER_NAME: "Fixture", GIT_COMMITTER_EMAIL: "fixture@example.test" },
  }).trim();
  git("init");
  const path = "apps/web/features/landing/i18n/en.ts";
  const notes = (contents = "") => {
    mkdirSync(dirname(join(cwd, path)), { recursive: true });
    writeFileSync(join(cwd, path), `{
  version: "1.0.0",
  features: [
${contents}
  ],
},
`);
  };
  const add = (title, body = "") => {
    git("add", ".");
    git("commit", "--allow-empty", "-m", title, "-m", body);
    return git("rev-parse", "HEAD");
  };
  notes();
  const previous = add("baseline");
  const fixed = add("fix: reduce redundant reads");
  notes('    "Added a feature described only in the release notes.",');
  add("docs: add the release note");
  const feature = add("Add a project timeline");
  git("rm", path);
  const missingNotes = add("fix: remove release notes");
  return { cwd, previous, fixed, feature, missingNotes, notes, add };
}

test("only eligible evidence reaches the trial offer boundary", (t) => {
  const { cwd, previous, fixed, feature } = history(t);
  const input = snapshot(fixed, feature);
  input.pulls = [{ repository, number: 9, merge_commit_sha: feature, merged_at: "2026-12-31",
    title: "Project timeline", body: "Changelog(feat): Project timelines." }];
  let offers = 0;
  const run = (input) => {
    const result = eligibilityReport(input, { cwd });
    if (result.state === "eligible") offers++;
    return result;
  };
  assert.equal(run(snapshot(previous, fixed)).state, "none");
  assert.equal(run(input).state, "unknown");
  assert.equal(offers, 0);
  const candidate = `commit:${feature}`;
  input.observations = { [candidate]: observation(feature, "on", "denied") };
  const blocked = run(input);
  assert.equal(blocked.unavailable[0].id, candidate);
  assert.equal(blocked.unknown.length, 1);
  input.observations[candidate] = { ...observation(feature), agent: "different-agent" };
  assert.equal(run(input).eligible.length, 0);
  input.observations[candidate] = observation(fixed);
  assert.equal(run(input).eligible.length, 0);
  input.observations[candidate] = observation(feature);
  const positive = run({ ...input, closingLine: "trial: RC-1171" });
  assert.equal(offers, 1);
  assert.equal(positive.eligible[0].pull, `${repoUrl}/pull/9`);
  assert.match(positive.unknown[0].ref, /en\.ts#L4$/);
  assert.equal(positive.mayClose, true);
});

test("release close requires one explicit line and rejects a self-linked trial", (t) => {
  const { cwd, previous, fixed, feature } = history(t);
  const input = snapshot(previous, feature);
  input.pulls = [{ repository, number: 9, merge_commit_sha: feature, merged_at: "2026-12-31",
    title: "feat: project timeline", body: "" }];
  input.observations = { [`commit:${feature}`]: observation(feature, "not-required") };
  for (const line of [undefined, "", "trial:", "trial: RC-1461", "trial: RC-1\ntrial: RC-2"]) {
    assert.equal(eligibilityReport({ ...input, closingLine: line }, { cwd }).mayClose, false);
  }
  assert.equal(eligibilityReport({ ...snapshot(previous, fixed), closingLine: "trial: RC-1" }, { cwd }).mayClose, false);
  assert.equal(eligibilityReport({ ...input, closingLine: "none" }, { cwd }).mayClose, true);
});

test("invalid receipts fail, rollback and same SHA are silent, missing source is unknown", (t) => {
  const { cwd, previous, fixed, missingNotes } = history(t);
  assert.throws(() => eligibilityReport({ ...snapshot(previous, fixed), served: null }, { cwd }), /invalid ordered pair/);
  assert.equal(eligibilityReport(snapshot(previous, previous), { cwd }).state, "none");
  assert.equal(eligibilityReport(snapshot(fixed, previous), { cwd }).state, "rollback");
  const result = eligibilityReport(snapshot(fixed, missingNotes), { cwd });
  assert.equal(result.state, "unknown");
  assert.deepEqual(result.eligible, []);
  assert.equal(result.missingSources[0].source, "Release notes");
});

test("a large inventory keeps every entry and still checks the release close line", (t) => {
  const { cwd, feature, notes, add } = history(t);
  notes(Array.from({ length: 101 }, (_, i) => `    "Feature ${i + 1}",`).join("\n"));
  const served = add("feat: add another feature alongside the notes");
  const input = {
    ...snapshot(feature, served),
    observations: { [`commit:${served}`]: observation(served) },
    closingLine: "trial: RC-1171",
  };
  const report = eligibilityReport(input, { cwd });
  assert.equal(report.unknown.length, 101);
  assert.deepEqual(report.eligible.map(({ id }) => id), [`commit:${served}`]);
  assert.equal(report.mayClose, true);
  assert.equal(eligibilityReport({ ...input, closingLine: undefined }, { cwd }).mayClose, false);
});

test("one invalid changelog is reported without losing other commits", (t) => {
  const { cwd, feature, add, notes } = history(t);
  notes();
  const first = add("feat: first valid change");
  const invalid = add("feat: change with invalid metadata", "Changelog(feat): See RC-1526.");
  const last = add("feat: last valid change");
  const report = eligibilityReport(snapshot(feature, last), { cwd });
  assert.equal(report.state, "unknown");
  assert.deepEqual(report.unknown.map(({ ref }) => ref).sort(),
    [`${repoUrl}/commit/${first}`, `${repoUrl}/commit/${last}`].sort());
  assert.deepEqual(report.missingSources, [{
    source: "Merged changelog metadata",
    problem: "Invalid Changelog line.",
    ref: `${repoUrl}/commit/${invalid}`,
  }]);
});

test("real served range, actual receipt IDs, unknown stays separate from eligible", {
  skip: process.env.REPLAY_E5_ADOPTION !== "1" && "Set REPLAY_E5_ADOPTION=1 in a complete checkout",
}, (t) => {
  const input = {
    ...snapshot(realPrevious, realServed),
    previous: deploy(realPrevious, "8995772509", "53054842491", "2026-12-31T23:45:57Z"),
    served: deploy(realServed, "9001674511", "53106181680", "2027-01-01T08:02:10Z"),
    pulls: [{ repository, number: 716, merge_commit_sha: realServed, merged_at: "2026-12-31",
      title: "feat(guards): warn on unsupported causes in agent replies", body: "" }],
  };
  const cmd = spawnSync(process.execPath, ["scripts/release-adoption.mjs"], {
    input: JSON.stringify(input), encoding: "utf8",
  });
  assert.equal(cmd.status, 0, cmd.stderr);
  const report = JSON.parse(cmd.stdout);
  assert.equal(report.state, "unknown");
  assert.ok(report.unknown.some(({ id }) => id.startsWith("note:0.19.2:")));
  assert.ok(report.unknown.some(({ pull }) => pull?.endsWith("/716")));
  const positive = eligibilityReport({
    ...input, observations: { [`commit:${realServed}`]: observation(realServed) },
  });
  assert.equal(positive.eligible.length, 1);
  assert.equal(positive.eligible[0].id, `commit:${realServed}`);
  t.diagnostic(`${report.unknown.length} evidence IDs; positive replay uses a synthetic capability observation`);
});
