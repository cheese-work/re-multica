import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

import { checkLedger } from "./check-fork-features.mjs";

const ledger = readFileSync(new URL("../FORK-FEATURES.md", import.meta.url), "utf8");

test("the repository ledger is consistent", () => {
  assert.deepEqual(checkLedger(ledger), []);
});

test("a planned row cannot cite a PR and a delivered row needs one", () => {
  const broken = ledger
    .replace("| S1 | Reconcile PR lifecycle from the existing REST snapshot | planned | public | — |",
      "| S1 | Reconcile PR lifecycle from the existing REST snapshot | planned | public | #9 |")
    .replace(/\| S0 \| (.*) \| delivered \| public \| #\d+ \|/, "| S0 | $1 | delivered | public | — |");
  const errors = checkLedger(broken);
  assert.ok(errors.includes("S1: a planned row cannot cite a PR"), errors.join("\n"));
  assert.ok(errors.includes("S0: delivered row needs a merged PR number"), errors.join("\n"));
});

test("a row without its retirement test or rollback fails", () => {
  const broken = ledger.replace(/^- \*\*Retire when:\*\* Upstream refuses the same transition\.$/m, "- **Retire when:**");
  assert.ok(checkLedger(broken).includes("S5a: missing Retire when"));
  const noSection = ledger.replace("### S7 · ", "### S7x · ");
  assert.ok(checkLedger(noSection).some((e) => e.startsWith("S7: missing")));
});

test("an inflated or misreported ratio fails", () => {
  const inflated = ledger.replace("| Tree entries | Top-level repository entry touched | 2 | 5 | 48 | 10.4% | pass |",
    "| Tree entries | Top-level repository entry touched | 2 | 5 | 480 | 10.4% | pass |");
  assert.ok(checkLedger(inflated).includes("Tree entries: ratio is 10.4%, counts give 1.0%"));
  const hidden = ledger.replace("| 23 | 34.8% | revisit |", "| 23 | 34.8% | pass |");
  assert.ok(checkLedger(hidden).includes("Feature rows: result is pass, counts give revisit"));
  const padded = ledger.replace("| 23 | 34.8% | revisit |", "| 40 | 20.0% | pass |");
  assert.ok(checkLedger(padded).some((e) => e.startsWith("Feature rows must be")));
});

test("a missing ledger or unknown verdict fails", () => {
  assert.deepEqual(checkLedger("# Fork features\n"), [
    "Ledger table missing or header is not | ID | Change | Status | Verdict | PR |",
  ]);
  const badVerdict = ledger.replace("| S6 | Highlight mentions of the current user and `@all` | planned | public |",
    "| S6 | Highlight mentions of the current user and `@all` | planned | keep |");
  assert.ok(checkLedger(badVerdict).includes("S6: verdict must be public, private-config, plugin-<name> or drop"));
});
