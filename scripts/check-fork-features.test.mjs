import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  checkLedger,
  featureShare,
  mergedButPlanned,
  needsUpstreamCheck,
  readEntries,
  touchedEntries,
  unrecordedFolders,
} from "./check-fork-features.mjs";

const row = (id) => `### ${id} · Change

- **Gap:** g
- **Reproduce:** r
- **Retire when:** w
- **Rollback:** b
`;

// Fixed fixture: 2 public rows and 4 classified units, so the share is 2/6.
const fixture = ({
  s0 = "| S0 | Ledger | delivered | public | #2 |",
  s1 = "| S1 | Fix | planned | public | — |",
  sections = row("S0") + "\n" + row("S1"),
  units = ["| Unit A | drop |", "| Unit B | plugin-x |", "| Unit C | drop |", "| Unit D | drop |"],
} = {}) => `# Fork features

## Ledger

| ID | Change | Status | Verdict | PR |
| --- | --- | --- | --- | --- |
${s0}
${s1}

${sections}
## Classified, not carried

| Unit | Verdict |
| --- | --- |
${units.join("\n")}
`;

test("the repository ledger and the fixture are consistent", () => {
  const url = new URL("../FORK-FEATURES.md", import.meta.url);
  assert.deepEqual(checkLedger(readFileSync(url, "utf8"), readEntries(fileURLToPath(url))), []);
  assert.deepEqual(checkLedger(fixture()), []);
});

test("a planned row cannot cite a PR and a delivered row needs one", () => {
  const errors = checkLedger(fixture({
    s0: "| S0 | Ledger | delivered | public | — |",
    s1: "| S1 | Fix | planned | public | #9 |",
  }));
  assert.ok(errors.includes("S0: delivered row needs a merged PR number"), errors.join("\n"));
  assert.ok(errors.includes("S1: a planned row cannot cite a PR"), errors.join("\n"));
});

test("a row without its retirement test or section fails", () => {
  const noRetire = row("S1").replace("- **Retire when:** w", "- **Retire when:**");
  assert.ok(checkLedger(fixture({ sections: row("S0") + "\n" + noRetire })).includes("S1: missing Retire when"));
  assert.ok(checkLedger(fixture({ sections: row("S0") })).includes('S1: missing "### S1 · ..." section'));
});

const entry = (name, change = "Other fix") => ({
  name,
  body: `### ${name} · ${change}\n\n- **Status:** planned\n- **Verdict:** public\n- **PR:** —\n` + row(name).split("\n").slice(2).join("\n"),
});

test("a per-change file is validated and counted like a row", () => {
  assert.deepEqual(checkLedger(fixture(), [entry("other-fix")]), []);
  assert.equal(featureShare(fixture(), [entry("other-fix")]), "3 public / 7 classified");
  const bad = { name: "other-fix", body: "### wrong · Fix\n" };
  const errors = checkLedger(fixture(), [bad]);
  assert.ok(errors.includes('fork-features/other-fix.md: heading must be "### other-fix · <change>"'), errors.join("\n"));
  assert.ok(errors.includes("other-fix: missing Rollback"), errors.join("\n"));
});

test("one feature cannot be counted twice", () => {
  const units = ["| Unit A | drop |", "| `Fix` | drop |"];
  assert.ok(checkLedger(fixture({ units })).includes('a classified unit: "`Fix`" is already counted as S1'));
  const errors = checkLedger(fixture(), [entry("other-fix", "fix.")]);
  assert.ok(errors.includes('other-fix: "fix." is already counted as S1'), errors.join("\n"));
});

test("a section without its ledger row fails", () => {
  assert.ok(checkLedger(fixture({ s1: "" })).includes("S1: section has no ledger row"));
});

test("a missing ledger or unknown verdict fails", () => {
  assert.deepEqual(checkLedger("# Fork features\n"), [
    "Ledger table missing or header is not | ID | Change | Status | Verdict | PR |",
  ]);
  assert.ok(checkLedger(fixture({ s1: "| S1 | Fix | planned | keep | — |" }))
    .includes("S1: verdict must be public, private-config, plugin-<name> or drop"));
  assert.ok(checkLedger(fixture({ units: ["| Unit A | public |", "| Unit B | plugin-x |", "| Unit C | drop |", "| Unit D | drop |"] }))
    .includes('Classified unit "Unit A" needs a non-public verdict'));
});

const SHA = "8398936ae8ac2a9bde52dd9bb63392debbb6ec19";
const checked = (value) => {
  const e = entry("other-fix");
  return { name: e.name, body: `${e.body}- **Upstream checked:** ${value}\n` };
};
const fieldErrors = (e, touched) =>
  checkLedger(fixture(), [e], touched).filter((m) => m.includes("Upstream checked"));

test("an entry the PR touches needs a well-formed Upstream checked field", () => {
  const touched = new Set(["other-fix"]);
  assert.equal(fieldErrors(entry("other-fix"), touched).length, 1);
  for (const good of [
    `${SHA} 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/13519; lacks: open questions`,
    `${SHA} 2026-12-26; nearest: none (searched: quiet window, debounce); lacks: any debounce`,
  ]) assert.deepEqual(fieldErrors(checked(good), touched), [], good);
  for (const bad of [
    "yes",
    `8398936 2026-12-26; nearest: none (searched: x); lacks: y`,
    `${SHA} 2026-13-45; nearest: none (searched: x); lacks: y`,
    `${SHA} 2026-12-26; nearest: none; lacks: y`,
    `${SHA} 2026-12-26; nearest: none (searched: x); lacks:`,
    `${SHA} 2026-12-26; nearest: something; lacks: y`,
  ]) assert.equal(fieldErrors(checked(bad), touched).length, 1, bad);
});

test("an untouched old entry passes without Upstream checked", () => {
  assert.deepEqual(checkLedger(fixture(), [entry("other-fix")], new Set()), []);
  assert.deepEqual(checkLedger(fixture(), [entry("other-fix")]), []);
});

test("touched entries are the added or changed files since the base", () => {
  const dir = mkdtempSync(join(tmpdir(), "fork-features-"));
  const git = (...args) => execFileSync("git", ["-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", ...args]);
  const put = (name, text) => writeFileSync(join(dir, "fork-features", name), text);
  git("init", "-q");
  mkdirSync(join(dir, "fork-features"));
  for (const name of ["old.md", "edited.md", "gone.md", "README.md"]) put(name, `${name}\n`);
  git("add", "-A");
  git("commit", "-qm", "base");
  git("tag", "base");
  put("edited.md", "more\n");
  put("new.md", "new\n");
  put("README.md", "docs\n");
  rmSync(join(dir, "fork-features", "gone.md"));
  git("add", "-A");
  git("commit", "-qm", "head");
  assert.deepEqual([...touchedEntries(join(dir, "FORK-FEATURES.md"), "base")].sort(), ["edited", "new"]);
  rmSync(dir, { recursive: true, force: true });
});

// A repository whose base holds the given files, one commit per step.
function repo(t, ...steps) {
  const dir = mkdtempSync(join(tmpdir(), "fork-features-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const git = (...args) => execFileSync("git", ["-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", ...args]);
  const commit = (files) => {
    for (const [file, text] of Object.entries(files)) {
      mkdirSync(dirname(join(dir, file)), { recursive: true });
      writeFileSync(join(dir, file), text);
    }
    git("add", "-A");
    git("commit", "-qm", "step");
  };
  git("init", "-q");
  steps.forEach(commit);
  return { ledger: join(dir, "FORK-FEATURES.md"), git, commit };
}

const file = (name, status = "planned", note = "g") =>
  `### ${name} · ${name}\n\n- **Status:** ${status}\n- **Verdict:** public\n- **PR:** ${status === "planned" ? "—" : "#7"}\n- **Gap:** ${note}\n`;

function prCheck(r, title, body) {
  const script = fileURLToPath(new URL("./check-fork-features.mjs", import.meta.url));
  const eventPath = join(dirname(r.ledger), "event.json");
  writeFileSync(eventPath, JSON.stringify({ pull_request: { title, body } }));
  return spawnSync(process.execPath, [script, r.ledger, "--base", "base", "--pr-event", eventPath], { encoding: "utf8" });
}

test("the PR check requires a real ledger entry for a product feature", (t) => {
  const entry = (name) => file(name, "delivered") +
    "- **Verdict:** public\n- **Reproduce:** r\n- **Retire when:** w\n- **Rollback:** b\n";
  const r = repo(t, {
    "FORK-FEATURES.md": fixture(),
    "fork-features/existing.md": entry("existing"),
    "fork-features/removed.md": entry("removed"),
    "server/a.go": "package server\n",
  });
  r.git("tag", "base");
  r.git("rm", "fork-features/removed.md");
  r.commit({
    "server/a.go": "package server // change\n",
    "fork-features/README.md": "New ledger instructions\n",
    "FORK-FEATURES.md": fixture().replace("# Fork features", "# Fork features and instructions"),
  });

  const title = "[squash] feat(server)!: new behavior";
  for (const body of [null, "Fork-Feature: missing", "Fork-Feature: removed", "<!-- Fork-Feature: S0 -->"]) {
    const result = prCheck(r, title, body);
    assert.equal(result.status, 1, result.stderr);
    assert.match(result.stderr, /needs a fork ledger entry/);
  }
  for (const body of ["Fork-Feature: S0", "Fork-Feature: `existing`\r\n"]) {
    assert.match(prCheck(r, title, body).stderr, /Add this standalone PR description line: Upstream checked:/);
    const receipt = "Upstream checked: " + "a".repeat(40) + " 2026-12-29; nearest: none (searched: workflow); lacks: automatic dispatch";
    const result = prCheck(r, title, body.trimEnd() + "\n" + receipt);
    assert.equal(result.status, 0, result.stderr);
  }
  assert.equal(prCheck(r, "fix(server): repair behavior", null).status, 0);

  r.commit({ "fork-features/new.md": entry("new") });
  assert.equal(prCheck(r, title, null).status, 0);
});

test("the PR check lets a feature title through with only docs and tests", (t) => {
  const r = repo(t, { "FORK-FEATURES.md": fixture() });
  r.git("tag", "base");
  r.commit({
    "apps/docs/client.tsx": "export const Example = null;\n",
    "server/a_test.go": "package server\n",
    "packages/views/view.test.tsx": "export const Test = null;\n",
  });
  const result = prCheck(r, "feat: documentation example", null);
  assert.equal(result.status, 0, result.stderr);
});

test("a touched planned entry whose code is already on the base fails", (t) => {
  const r = repo(
    t,
    { "FORK-FEATURES.md": fixture() },
    { "fork-features/shipped.md": file("shipped"), "server/a/a.go": "package a\n" },
    { "fork-features/paper.md": file("paper") },
    { "fork-features/untouched.md": file("untouched"), "server/b/b.go": "package b\n" },
  );
  r.git("tag", "base");
  r.commit({
    "fork-features/shipped.md": file("shipped", "planned", "edited"),
    "fork-features/paper.md": file("paper", "planned", "edited"),
    "fork-features/fresh.md": file("fresh"),
    "server/c/c.go": "package c\n",
  });
  assert.deepEqual(mergedButPlanned(r.ledger, "base").map((e) => e.split(":")[0]), ["shipped"]);
});

test("a touched planned ledger row whose code is already on the base fails", (t) => {
  const r = repo(t, { "FORK-FEATURES.md": fixture(), "server/a/a.go": "package a\n" });
  r.git("tag", "base");
  r.commit({ "FORK-FEATURES.md": fixture({ sections: row("S0") + "\n" + row("S1") + "- **Note:** n\n" }) });
  assert.deepEqual(mergedButPlanned(r.ledger, "base").map((e) => e.split(":")[0]), ["S1"]);
});

test("a new fork-only production folder needs an entry that names it", (t) => {
  const r = repo(t, { "FORK-FEATURES.md": fixture(), "server/old/old.go": "package old\n" });
  r.git("checkout", "-qb", "upstream-main");
  r.commit({ "server/theirs/theirs.go": "package theirs\n" });
  r.git("checkout", "-qb", "head", "HEAD~1");
  r.git("tag", "base");
  r.commit({
    "server/old/more.go": "package old\n",
    "server/theirs/theirs.go": "package theirs\n",
    "server/mine/mine.go": "package mine\n",
    "server/mine/sub/sub.go": "package sub\n",
    "server/named/named.go": "package named\n",
    "apps/docs/content/notes/a.mdx": "text\n",
    "packages/views/only-tests/a.test.ts": "test\n",
    "fork-features/named.md": `${file("named")}- **Scope:** \`server/named\`\n`,
  });
  assert.deepEqual(unrecordedFolders(r.ledger, "base", "upstream-main").map((e) => e.split(":")[0]), ["server/mine"]);
});

test("changing only Status and PR needs no new Upstream checked", (t) => {
  const r = repo(t, { "fork-features/a.md": file("a"), "fork-features/b.md": file("b") });
  r.git("tag", "base");
  r.commit({ "fork-features/a.md": file("a", "delivered"), "fork-features/b.md": file("b", "delivered", "edited") });
  assert.deepEqual([...needsUpstreamCheck(r.ledger, "base")], ["b"]);
});

test("what the base changed after the branch was cut is not the branch's change", (t) => {
  const r = repo(
    t,
    { "FORK-FEATURES.md": fixture(), "server/a/a.go": "package a\n" },
    { "fork-features/late.md": file("late"), "server/b/b.go": "package b\n" },
  );
  r.git("checkout", "-qb", "base");
  r.commit({
    "FORK-FEATURES.md": fixture({ s1: "| S1 | Fix | delivered | public | #3 |" }),
    "fork-features/late.md": file("late", "delivered"),
  });
  r.git("checkout", "-qb", "head", "HEAD~1");
  r.commit({ "server/a/a.go": "package a // head\n" });
  assert.deepEqual(mergedButPlanned(r.ledger, "base"), []);
  r.commit({ "fork-features/late.md": file("late", "planned", "edited") });
  assert.deepEqual([...needsUpstreamCheck(r.ledger, "base")], ["late"]);
  assert.deepEqual(mergedButPlanned(r.ledger, "base").map((e) => e.split(":")[0]), ["late"]);
});

test("a new folder inside a recorded fork folder needs no entry of its own", (t) => {
  const r = repo(t, {
    "FORK-FEATURES.md": fixture(),
    "fork-features/pool.md": `${file("pool", "delivered")}- **Scope:** \`server/internal/pool/\`, \`server/internal/theirs\`\n`,
    "server/internal/theirs/a.go": "package theirs\n",
    "server/internal/pool/a.go": "package pool\n",
  });
  r.git("branch", "upstream-main");
  r.git("rm", "-qr", "server/internal/pool");
  r.git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "upstream has no pool");
  r.git("branch", "-f", "upstream-main");
  r.git("reset", "-q", "--hard", "HEAD~1");
  r.git("tag", "base");
  r.commit({ "server/internal/pool/sub/b.go": "package sub\n", "server/internal/theirs/mine/c.go": "package mine\n" });
  assert.deepEqual(unrecordedFolders(r.ledger, "base", "upstream-main").map((e) => e.split(":")[0]), ["server/internal/theirs/mine"]);
});

test("reports the current product title from the base locale without blocking the PR", (t) => {
  const en = "packages/views/locales/en";
  const receipt = "- **Upstream checked:** " + "a".repeat(40) +
    " 2026-12-30; nearest: none (searched: workspace stop, pause agent runs); lacks: all-run stop.\n";
  const stop = file("workspace-stop", "delivered") + receipt +
    ["Reproduce", "Retire when", "Rollback"].map(key => `- **${key}:** proof\n`).join("");
  const r = repo(t, {
    "FORK-FEATURES.md": fixture(),
    [en + "/settings.json"]: JSON.stringify({ dispatch_pause: { title: "Pause agent runs" } }),
    [en + "/runs.json"]: JSON.stringify({ stop: { title: "Start an agent" } }),
  });
  r.git("branch", "base");
  r.commit({
    "fork-features/workspace-stop.md": stop,
    [en + "/settings.json"]: JSON.stringify({ stop: { title: "Workspace stop" } }),
  });
  const cli = fileURLToPath(new URL("./check-fork-features.mjs", import.meta.url));
  const result = spawnSync(process.execPath, [cli, r.ledger, "--base", "base"], { encoding: "utf8" });
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /report only.*pause agent runs.*Pause agent runs.*dispatch_pause.title/);
  assert.doesNotMatch(result.stdout, /→ "Workspace stop"/);
});
