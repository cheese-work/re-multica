import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

import { checkLedger } from "./check-fork-features.mjs";

const row = (id) => `### ${id} · Change

- **Gap:** g
- **Reproduce:** r
- **Retire when:** w
- **Rollback:** b
`;

// Fixed fixture: 1 delivered and 1 planned public row, 4 classified units, so
// feature rows are 2/6 = 33.3%.
const fixture = ({
  s0 = "| S0 | Ledger | delivered | public | #2 |",
  s1 = "| S1 | Fix | planned | public | — |",
  sections = row("S0") + "\n" + row("S1"),
  units = ["| Unit A | drop |", "| Unit B | plugin-x |", "| Unit C | drop |", "| Unit D | drop |"],
  features = "| Feature rows | u | 1 | 2 | 6 | 33.3% | revisit |",
  tree = "| Tree entries | u | 1 | 2 | gap | gap | gap |",
  clusters = "| Clusters | u | 1 | 2 | gap | gap | gap |",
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

## Architecture C check

| Group | Unit | Public delivered | Public planned | Classified | Ratio | Result |
| --- | --- | --- | --- | --- | --- | --- |
${features}
| PRs | u | 1 | 2 | gap | gap | gap |
${tree}
${clusters}
`;

test("the repository ledger and the fixture are consistent", () => {
  const ledger = readFileSync(new URL("../FORK-FEATURES.md", import.meta.url), "utf8");
  assert.deepEqual(checkLedger(ledger), []);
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

test("duplicate units cannot turn a revisit into a pass", () => {
  const errors = checkLedger(fixture({
    units: ["| Unit A | drop |", "| Unit B | plugin-x |", "| Unit C | drop |", "| Unit D | drop |", "| Unit D | drop |", "| unit  d | drop |"],
    features: "| Feature rows | u | 1 | 2 | 8 | 25.0% | pass |",
  }));
  assert.ok(errors.includes('a classified unit: "Unit D" is already counted as a classified unit'), errors.join("\n"));
  assert.ok(errors.includes("Feature rows must be 1 delivered / 2 planned / 6 classified, from the tables"), errors.join("\n"));
});

test("one feature cannot count as both planned and dropped, or under two ledger IDs", () => {
  const fourUnits = ["| Unit A | drop |", "| Unit B | plugin-x |", "| Unit C | drop |", "| Unit D | drop |"];
  const dropped = checkLedger(fixture({
    units: [...fourUnits, "| `Fix` | drop |", "| Unit E | drop |"],
    features: "| Feature rows | u | 1 | 2 | 8 | 25.0% | pass |",
  }));
  assert.ok(dropped.includes('a classified unit: "`Fix`" is already counted as S1'), dropped.join("\n"));
  assert.ok(dropped.includes("Feature rows must be 1 delivered / 2 planned / 7 classified, from the tables"), dropped.join("\n"));
  const renamed = checkLedger(fixture({
    s1: "| S1 | Fix | planned | public | — |\n| S9 | fix. | planned | drop | — |",
    sections: row("S0") + "\n" + row("S1") + "\n" + row("S9"),
    features: "| Feature rows | u | 1 | 2 | 7 | 28.6% | pass |",
  }));
  assert.ok(renamed.includes('S9: "fix." is already counted as S1'), renamed.join("\n"));
  const distinct = fixture({ units: [...fourUnits, "| Unit E | drop |"], features: "| Feature rows | u | 1 | 2 | 7 | 28.6% | pass |" });
  assert.deepEqual(checkLedger(distinct), []);
});

test("a section without its ledger row fails", () => {
  const errors = checkLedger(fixture({ s1: "", features: "| Feature rows | u | 1 | 1 | 5 | 20.0% | pass |" }));
  assert.ok(errors.includes("S1: section has no ledger row"), errors.join("\n"));
});

test("a misreported feature-row ratio or result fails", () => {
  assert.ok(checkLedger(fixture({ features: "| Feature rows | u | 1 | 2 | 6 | 33.3% | pass |" }))
    .includes("Feature rows: result is pass, counts give revisit"));
  assert.ok(checkLedger(fixture({ features: "| Feature rows | u | 1 | 2 | 6 | 30.0% | revisit |" }))
    .includes("Feature rows: ratio is 30.0%, counts give 33.3%"));
  assert.ok(checkLedger(fixture({ features: "| Feature rows | u | 1 | 2 | gap | gap | gap |" }))
    .includes("Feature rows: counts come from the tables, so they cannot be gap"));
});

test("groups without per-unit verdicts must report gap, even with consistent arithmetic", () => {
  const errors = checkLedger(fixture({
    tree: "| Tree entries | u | 1 | 5 | 480 | 1.0% | pass |",
    clusters: "| Clusters | u | 1 | 3 | 90 | 3.3% | pass |",
  }));
  assert.ok(errors.includes("Tree entries: no table gives each unit a verdict, so classified, ratio and result must be gap"));
  assert.ok(errors.includes("Clusters: no table gives each unit a verdict, so classified, ratio and result must be gap"));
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
