import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { checkGate } from "./ci-scope.mjs";

const workflow = readFileSync(new URL("../.github/workflows/ci.yml", import.meta.url), "utf8");
const jobs = Object.fromEntries(
  [...workflow.matchAll(/^  ([\w-]+):\n((?:^ {4}.*\n|^\n|^  #.*\n)*)/gm)].map(([, name, body]) => [name, body]),
);

test("review labels, readiness, and later pushes start CI for the current PR revision", () => {
  assert.match(jobs.pull_request, /types: \[opened, synchronize, reopened, ready_for_review, labeled\]/);
  assert.match(jobs.changes, /draft_ci: .*github.event_name == 'pull_request' && github.event.pull_request.draft == true && !contains\(github.event.pull_request.labels\.\*\.name, 'codex-review'\)/);
  assert.match(workflow, /cancel-in-progress: \$\{\{ github.event_name == 'pull_request' \}\}/);
});

test("draft authors have a command to request full CI before waiting for review", () => {
  const label = jobs.changes.match(/draft_ci: .*labels\.\*\.name, '([^']+)'/)[1];
  const instructions = readFileSync(new URL("../AGENTS.md", import.meta.url), "utf8");
  assert.ok(
    instructions.includes(`gh pr edit <number> --add-label ${label}`),
    `AGENTS.md must show authors how to apply ${label} to run full CI on a draft`,
  );
});

test("draft runs cannot pass either required gate, even when their light jobs succeed", () => {
  for (const name of ["backend", "frontend"]) {
    assert.match(jobs[name], /^    if: \$\{\{ always\(\) && needs.changes.outputs.deferred != 'true' \}\}$/m);
    assert.match(jobs[name], /run: node scripts\/ci-scope.mjs gate/);
    const needs = { changes: { result: "success", outputs: { draft_ci: "true", backend: "false", frontend: "false" } } };
    assert.throws(() => checkGate(needs, {}), /Draft CI is advisory/);
    needs.changes.outputs.draft_ci = "false";
    assert.doesNotThrow(() => checkGate(needs, {}));
  }
});

test("drafts run affected tests while deferring expensive full CI jobs", () => {
  for (const name of ["frontend-build", "frontend-views-test", "e2e", "backend-agent-tests", "backend-handler-tests", "backend-migrate-tests", "windows-execenv"]) {
    assert.match(jobs[name], /^    if: .*needs.changes.outputs.draft_ci != 'true'/m);
  }
  assert.match(jobs["frontend-test"], /turbo typecheck lint test --filter="\.\.\.\[HEAD\^1\]"/);
  assert.match(jobs["backend-tests"], /go-test-scope.mjs/);
});
