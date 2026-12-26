import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { GUARDS, selectChecks, SLOW_PACKAGES } from "./prepush.mjs";

const root = fileURLToPath(new URL("..", import.meta.url));
const names = (files) => selectChecks(root, files, "base").checks.map((check) => check.name);

test("guards run even when nothing they own changed", () => {
  for (const files of [[], ["README.md"], ["apps/web/app/layout.tsx"]]) {
    assert.equal(names(files).filter((name) => name.startsWith("Guard ")).length, GUARDS.length);
  }
});

test("guard files and slow packages exist", () => {
  for (const path of [...GUARDS.flat(), ...SLOW_PACKAGES]) assert.ok(existsSync(join(root, "server", path)), path);
});

test("checks follow the changed files", () => {
  assert.ok(!names(["README.md"]).includes("Go vet"));
  assert.ok(!names(["server/internal/cli/client.go"]).includes("Typecheck and lint changed packages"));
  assert.ok(names(["server/internal/cli/client.go"]).includes("Unit tests of changed packages"));
  assert.ok(names(["server/pkg/db/queries/issue.sql"]).includes("Generated SQL is current"));
  assert.ok(names(["server/migrations/990001_x.up.sql"]).includes("Fork migration range"));
  assert.ok(names(["packages/core/index.ts"]).includes("Typecheck and lint changed packages"));
});

test("database packages are reported and slow ones run only their changed tests", () => {
  const result = selectChecks(root, [
    "server/internal/handler/issue.go",
    "server/internal/daemon/client.go",
    "server/cmd/multica/cmd_auth_test.go",
  ], "base");
  assert.deepEqual(result.skipped, ["internal/handler (needs a database)", "internal/daemon (slow, no changed test)"]);
  const slow = result.checks.find((check) => check.name === "Changed tests in cmd/multica");
  const run = new RegExp(slow.args[slow.args.indexOf("-run") + 1]);
  assert.ok(!run.test("TestMain"));
  const declared = readFileSync(join(root, "server/cmd/multica/cmd_auth_test.go"), "utf8").match(/^func (Test\w+)\(t /m)[1];
  assert.ok(run.test(declared));
});

test("database URL helper callers stay out of database-free checks", () => {
  const { checks, skipped } = selectChecks(root, [
    "server/internal/querycancel/querycancel_test.go",
  ], "base");
  assert.ok(skipped.includes("internal/querycancel (needs a database)"));
  assert.ok(!checks.some((check) => check.name === "Unit tests of changed packages"));
});
