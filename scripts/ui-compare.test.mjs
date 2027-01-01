import assert from "node:assert/strict";
import test from "node:test";
import { compareCaptures } from "./ui-compare.mjs";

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
