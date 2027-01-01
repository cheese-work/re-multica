import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { editProject, planEdit, releaseSummary, syncProject } from "./project-release-tracks.mjs";

const repo = "example/fixture";
const now = new Date("2026-12-31T12:00:00Z");
const later = new Date("2027-01-01T12:00:00Z");
const release = (number, version, updated = "2026-12-31T00:00:00Z") => ({
  number,
  title: `Release ${version}`,
  updated_at: updated,
  base: { ref: "main" },
  head: { ref: `release/${version}`, sha: String(number), repo: { full_name: repo } },
  labels: [],
});

test("two open tracks, a dormant track, incoming PRs and holds", () => {
  const pulls = [
    release(1, "1.0.0", "2026-12-17T12:00:00Z"),
    { ...release(2, "1.0.19"), title: "Release 1.0.19 [squash]" },
    {
      number: 3, title: "fix", base: { ref: "release/1.0.0" },
      labels: [{ name: "hold" }],
    },
    { ...release(4, "2.0.0"), head: { ref: "elsewhere" } },
  ];
  const github = (route, paginated) => {
    if (paginated) return pulls;
    if (route.includes("/tags/1.0.0")) return ["9", "10", "11-debug"].map((n) => ({ ref: `refs/tags/1.0.0-rc${n}` }));
    if (route.includes("/tags/1.0.19")) return [];
    assert.match(route, /compare\/1\.0\.0-rc10\.\.\.1\?/);
    return { ahead_by: 3, behind_by: 0 };
  };
  const summary = releaseSummary(github, repo, now, "Process links");
  assert.match(summary, /1\.0\.0\*\* .*dormant.*1\.0\.0-rc10.*3 commits after RC.*holds: \[#3\]/);
  assert.match(summary, /1\.0\.19\*\* .*last RC none.*open PRs into track: none/);
  assert.doesNotMatch(summary, /2\.0\.0/);
});

test("new RC recomputes the count and merged release disappears", () => {
  let rc = "01";
  let pulls = [release(10, "1.0.0")];
  const github = (route, paginated) => {
    if (paginated) return pulls;
    if (route.includes("/tags/")) return [{ ref: `refs/tags/1.0.0-rc${rc}` }];
    return { ahead_by: rc === "01" ? 2 : 0, behind_by: 0 };
  };
  const first = releaseSummary(github, repo, now, "Process links");
  assert.match(first, /rc01.*2 commits after RC/);
  rc = "02";
  const second = releaseSummary(github, repo, later, "Process links");
  assert.match(second, /rc02.*0 commits after RC/);
  assert.ok(planEdit(planEdit("", first, now).block, second, later));
  pulls = [];
  assert.match(releaseSummary(github, repo, later, "Process links"), /No open release tracks/);
});

test("no change skips write despite a later clock", () => {
  const description = planEdit("Human text", "summary", now).replacement;
  const result = syncProject({
    get: () => ({ description, description_revision: 3 }),
    edit: () => assert.fail("unexpected write"),
    read: () => "summary", now: later, apply: true,
  });
  assert.deepEqual(result, { changed: false, stale: false, block: undefined });
});

test("GitHub failure keeps old data, adds stale once, and clears it on recovery", () => {
  const original = planEdit("", "summary", now).block;
  let project = { description: `Before\n${original}\nAfter`, description_revision: 2 };
  const sync = (read) => syncProject({
    get: () => project,
    edit: ({ old, replacement }, revision) => {
      assert.equal(revision, project.description_revision);
      project = { description: project.description.replace(old, () => replacement), description_revision: revision + 1 };
    },
    read, now: later, apply: true,
  });
  const fail = () => { throw new Error("GitHub unavailable"); };
  assert.equal(sync(fail).stale, true);
  assert.match(project.description, /^Before\n[\s\S]*Stale[\s\S]*summary\n\nLast successful change: 2026-12-31[\s\S]*\nAfter$/);
  assert.equal(sync(fail).changed, false);
  assert.equal(sync(() => "summary").stale, false);
  assert.doesNotMatch(project.description, /Stale/);
});

test("concurrent human edit rejects the stale revision and a retry preserves human text", () => {
  let project = { description: "Original", description_revision: 5 };
  const options = {
    get: () => project,
    edit: ({ old, replacement }, revision) => {
      if (revision !== project.description_revision) throw new Error("conflict");
      project = { description: project.description.replace(old, () => replacement), description_revision: revision + 1 };
    },
    read: () => {
      project = { description: "Original\nHuman update", description_revision: 6 };
      return "summary";
    },
    now, apply: true,
  };
  assert.throws(() => syncProject(options), /conflict/);
  assert.equal(project.description, "Original\nHuman update");
  syncProject({ ...options, read: () => "summary" });
  assert.match(project.description, /^Original\nHuman update\n\n## Release tracks \(generated\)/);
});

test("malformed markers fail closed and preview skips write", () => {
  assert.throws(() => planEdit("End of generated release tracks.", "summary", now), /markers/);
  assert.equal(syncProject({
    get: () => ({ description: "" }), edit: () => assert.fail("unexpected write"),
    read: () => "summary", now, apply: false,
  }).changed, true);
});

test("initializes an empty Overview with a revision-checked PUT", () => {
  const plan = planEdit("", "summary", now);
  editProject(
    () => assert.fail("an empty Overview has no text to match"),
    (method, route, flag, input, yes) => {
      assert.deepEqual([method, route, flag, yes], ["PUT", "/api/projects/example", "--input", "--yes"]);
      assert.deepEqual(JSON.parse(readFileSync(input, "utf8")), {
        description: plan.block, expected_description_revision: 9,
      });
    },
    "example", plan, 9,
  );
});
