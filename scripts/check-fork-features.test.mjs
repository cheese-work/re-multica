import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

import { fileURLToPath } from "node:url";

import { checkLedger, featureShare, readEntries } from "./check-fork-features.mjs";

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
  assert.equal(featureShare(fixture(), [entry("other-fix")]), "3 public / 7 classified = 42.9% (revisit)");
  const bad = { name: "other-fix", body: "### wrong · Fix\n" };
  const errors = checkLedger(fixture(), [bad]);
  assert.ok(errors.includes('fork-features/other-fix.md: heading must be "### other-fix · <change>"'), errors.join("\n"));
  assert.ok(errors.includes("other-fix: missing Rollback"), errors.join("\n"));
});

test("the ledger table takes no new rows", () => {
  const rows = Array.from({ length: 30 }, (_, i) => `| S${i + 2} | Change ${i} | planned | public | — |`);
  const errors = checkLedger(fixture({ s1: ["| S1 | Fix | planned | public | — |", ...rows].join("\n") }));
  assert.ok(errors.includes("Ledger table is closed: add new changes as fork-features/<name>.md"));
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
