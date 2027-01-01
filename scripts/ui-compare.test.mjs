import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { compareCaptures, publishUiReport } from "./ui-compare.mjs";

const add = { role: "button", name: "Add", x: 220, y: 80, width: 50, height: 32 };
const edit = { ...add, name: "Edit", x: 290 };
const createIssue = { ...add, name: "New issue", y: 130 };
const frame = (elements) => ({ "project-overview-1440-light": elements });

test("reports an upstream button removed from the fork", () => {
  assert.deepEqual(compareCaptures(frame([add, edit]), frame([edit])), [
    { screen: "project-overview-1440-light", kind: "missing", role: "button", name: "Add" },
  ]);
});

test("permits a fork button that leaves both upstream buttons in place", () => {
  assert.deepEqual(compareCaptures(frame([add, edit]), frame([createIssue, edit, add])), []);
});

test("uses a distinct match for every occurrence of a role and name", () => {
  const secondAdd = { ...add, y: 140 };
  assert.deepEqual(compareCaptures(frame([add, secondAdd]), frame([secondAdd, add])), []);
  assert.equal(compareCaptures(frame([add, secondAdd]), frame([add]))[0].kind, "missing");
});

test("flags a visible button pushed out of place", () => {
  assert.equal(compareCaptures(frame([add]), frame([{ ...add, y: 200 }]))[0].kind, "moved");
});

test("reports missing captures and allows fork-only screens", () => {
  assert.deepEqual(compareCaptures(frame([add]), {}), [
    { screen: "project-overview-1440-light", kind: "capture missing" },
  ]);
  assert.deepEqual(compareCaptures(frame([add]), { ...frame([add]), "pull-requests-1440-light": [] }), []);
});

test("approves only the reviewed layout shift and machine-count replacement", (t) => {
  const out = mkdtempSync(join(tmpdir(), "upstream-ui-"));
  t.after(() => rmSync(out, { recursive: true, force: true }));
  const repo = fileURLToPath(new URL("../", import.meta.url));
  const views = { ...add, role: "link", name: "All views" };
  const machines = { ...add, name: "Machines 1" };
  const replacement = { ...machines, name: "Machines 1 · 1 daemons" };
  const report = (view, machine) => ({
    status: "ok",
    captures: {
      "list-1440-light": view ? [view] : [],
      "runtimes-1440-light": machine ? [machine] : [],
    },
  });
  const base = report(views, machines);
  const findings = (head) => publishUiReport(out, base, head, repo).findings;

  assert.deepEqual(findings(report({ ...views, y: 109 }, replacement)), []);
  assert.deepEqual(findings(report({ ...views, y: 160 })), [
    { screen: "list-1440-light", kind: "moved", role: "link", name: "All views", approved: undefined },
    { screen: "runtimes-1440-light", kind: "missing", role: "button", name: "Machines 1", approved: undefined },
  ]);
});
