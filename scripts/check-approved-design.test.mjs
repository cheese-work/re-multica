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

test("accepts commit-pinned images from this repository", () => {
  const base = "https://raw.githubusercontent.com/cheese-work/re-multica/";
  const commit = "7f2bcd6c08410d45c84f3a7f7bce0bc8fd1a37d4";
  const path = "/rc-1525/overview.png";
  const evidence = (url) => design + "\n![Running app](" + url + ")";

  assert.deepEqual(missingVisualEvidence([overview], evidence(base + commit + path), repo), []);
  assert.equal(missingVisualEvidence([overview], evidence(base + "main" + path), repo).length, 1);
  assert.equal(missingVisualEvidence([overview], evidence(base.replace("cheese-work", "other") + commit + path), repo).length, 1);
  assert.equal(missingVisualEvidence([overview], evidence(base + commit + "/README.md"), repo).length, 1);
});
