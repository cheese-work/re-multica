// This instance serves its own /changelog. An upstream sync can bring back a link
// to the upstream page, so no app code may name it.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("..", import.meta.url));

// Matches the URL itself and the constant upstream builds it from.
const UPSTREAM_LINK = "multica\\.ai(/[A-Za-z-]+)?/changelog|CHANGELOG_URL";

function search(pattern) {
  try {
    return execFileSync(
      "git",
      ["grep", "-nE", pattern, "--", "apps", "packages", ":!*.test.*"],
      { cwd: root, encoding: "utf8" },
    );
  } catch (error) {
    if (error.status === 1) return ""; // git grep: no match
    throw error;
  }
}

test("no app code links to the upstream changelog", () => {
  assert.equal(search(UPSTREAM_LINK), "", "Use CHANGELOG_PATH with useNavigation().getShareableUrl()");
});
