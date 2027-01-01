import assert from "node:assert/strict";
import test from "node:test";
import { missingVisualEvidence } from "./check-approved-design.mjs";

const repo = "cheese-work/re-multica";
const overview = "packages/views/projects/components/project-resources-section.tsx";
const design = "[Overview](https://github.com/cheese-work/re-multica/blob/main/design/rc-27/approved/kZGjqfuD2w.html)";
const photo = "![Running app](https://github.com/user-attachments/assets/12345678-abcd-1234-abcd-123456789012)";

test("requires both kinds of evidence for the affected screen", () => {
  assert.equal(missingVisualEvidence([overview], design, repo).length, 1);
  assert.equal(missingVisualEvidence([overview], photo, repo).length, 1);
  assert.deepEqual(missingVisualEvidence([overview], design + "\n" + photo, repo), []);
});

test("rejects commented evidence and unapproved or missing frames", () => {
  assert.equal(missingVisualEvidence([overview], design + "\n<!-- " + photo + " -->", repo).length, 1);
  assert.equal(missingVisualEvidence([overview], photo + "\n" + design.replace("kZGjqfuD2w", "missing"), repo).length, 1);
  assert.equal(missingVisualEvidence([overview], photo + "\n" + design.replace("/approved/", "/draft/"), repo).length, 1);
});

test("ignores code outside the mapped screen and its tests", () => {
  assert.deepEqual(missingVisualEvidence(["server/cmd/server/main.go"], "", repo), []);
  assert.deepEqual(missingVisualEvidence([overview.replace(".tsx", ".test.tsx")], "", repo), []);
});
