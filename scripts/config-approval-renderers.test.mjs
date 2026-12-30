import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";

const read = (path) => readFileSync(new URL(`../${path}`, import.meta.url), "utf8");

test("each server-visible configuration approval has a web card renderer", () => {
  const handlers = "server/internal/handler";
  const list = read(`${handlers}/config_approval_list.go`);
  const operationNames = /var configApprovalCardOperations = \[\]string\{([^}]+)\}/.exec(list)?.[1]
    .split(",").map((name) => name.trim()).filter(Boolean);
  assert.ok(operationNames?.length, "No card operations found in the server manifest");

  const constants = readdirSync(new URL(`../${handlers}`, import.meta.url))
    .filter((name) => name.endsWith(".go") && !name.endsWith("_test.go"))
    .flatMap((name) => Array.from(read(`${handlers}/${name}`).matchAll(/^const (\w+) = "([^"]+)"/gm)));
  const server = operationNames.map((name) => {
    const operation = constants.find(([, declared]) => declared === name)?.[2];
    assert.ok(operation, `Missing approval operation constant ${name}`);
    return operation;
  });
  const card = read("packages/views/common/config-approval-card.tsx");
  const renderers = Array.from(card.matchAll(/^    case "([^"]+)":/gm), ([, operation]) => operation);
  assert.deepEqual(renderers.sort(), server.sort());
});
