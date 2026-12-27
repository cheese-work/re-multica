import { execFileSync } from "node:child_process";
import { test } from "node:test";
import assert from "node:assert/strict";
import { matchesGlob } from "node:path";
import { filters } from "./ci-scope.mjs";

test("human preflight checks", () => {
  execFileSync("python3", ["scripts/human-preflight.test.py"], { stdio: "pipe" });
});

test("silent preflight trial", () => {
  execFileSync("python3", ["scripts/preflight-trial.test.py"], { stdio: "pipe" });
});

test("preflight changes select script-checks", () => {
  for (const file of ["scripts/human-preflight.py", "scripts/human-preflight.test.py",
    "scripts/preflight-trial.py", "scripts/preflight-trial.test.py"]) {
    assert.ok(filters.scripts.some((pattern) => matchesGlob(file, pattern)), file);
  }
});
