import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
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

test("marker text in prose or alongside a real block refuses the write", () => {
  const block = planEdit("", "old summary", now).block;
  for (const description of [
    "We use ## Release tracks (generated) in docs. End of generated release tracks. See the playbook.",
    "A note about ## Release tracks (generated).\n" + block,
    "## Release tracks (generated)\nOld data\nEnd of generated release tracks. A human note",
  ]) {
    assert.throws(() => syncProject({
      get: () => ({ description, description_revision: 3 }),
      edit: () => assert.fail("ambiguous Overview must stay untouched"),
      read: () => "new summary", now, apply: true,
    }), /release markers/);
  }
});

test("standalone CRLF markers delimit just the generated block", () => {
  const block = planEdit("", "old summary", now).block.replaceAll("\n", "\r\n");
  const description = "Human intro\r\n" + block + "\r\nHuman footer";
  assert.equal(planEdit(description, "old summary", later), null);
  const plan = planEdit(description, "new summary", later);
  assert.equal(plan.old, block);
  assert.equal(description.replace(plan.old, plan.replacement),
    "Human intro\r\n" + plan.block + "\r\nHuman footer");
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

test("the job profile is applied to every Multica read and write", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "release-tracks-test-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const cli = join(dir, "multica");
  const gh = join(dir, "gh");
  const config = join(dir, "config.json");
  const log = join(dir, "calls.jsonl");
  const script = fileURLToPath(new URL("./project-release-tracks.mjs", import.meta.url));

  writeFileSync(cli, String.raw`#!/usr/bin/env node
const fs = require("node:fs");
const args = process.argv.slice(2);
fs.appendFileSync(process.env.CALL_LOG, JSON.stringify(args) + "\n");
const command = (args[0] === "--profile" ? args.slice(2) : args).slice(0, 3).join(" ");
switch (command) {
  case "project list --output":
    console.log(JSON.stringify([{ id: "one", title: "existing" }, { id: "two", title: "empty" }]));
    break;
  case "project resource list": {
    const name = args.at(-3) === "one" ? "existing" : "empty";
    console.log(JSON.stringify([{ resource_type: "github_repo", resource_ref: { url: "https://github.com/example/" + name } }]));
    break;
  }
  case "project get one":
  case "project get two":
    console.log(JSON.stringify({ description: command.endsWith("one") ? "Human text" : "", description_revision: 3 }));
    break;
  case "project edit-description one":
  case "api PUT /api/projects/two":
    console.log("{}");
    break;
  default:
    process.exitCode = 1;
}
`, { mode: 0o700 });
  writeFileSync(gh, "#!/bin/sh\nprintf '[[]]\\n'\n", { mode: 0o700 });
  writeFileSync(config, JSON.stringify({
    owner: "example",
    repositories: ["existing", "empty"],
    processDocs: Array(2).fill("mention://doc/11111111-1111-1111-1111-111111111111"),
  }));

  for (const profile of [undefined, "scorecard"]) {
    const env = { ...process.env, MULTICA_CLI_PATH: cli, MULTICA_GH_PATH: gh, CALL_LOG: log };
    delete env.METRICS_CLI_PROFILE;
    if (profile) env.METRICS_CLI_PROFILE = profile;
    writeFileSync(log, "");
    execFileSync(process.execPath, [script, "--config", config, "--apply"], { env });
    const calls = readFileSync(log, "utf8").trim().split("\n").map((line) => JSON.parse(line));
    const prefix = profile ? ["--profile", profile] : [];
    for (const args of calls) {
      assert.deepEqual(args.slice(0, prefix.length), prefix);
      assert.ok(!args.slice(prefix.length).includes("--profile"));
    }
    assert.deepEqual(calls.map((args) => args.slice(prefix.length, prefix.length + 3)), [
      ["project", "list", "--output"],
      ["project", "resource", "list"],
      ["project", "get", "one"],
      ["project", "edit-description", "one"],
      ["project", "resource", "list"],
      ["project", "get", "two"],
      ["api", "PUT", "/api/projects/two"],
    ]);
  }
});
