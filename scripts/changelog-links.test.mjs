// Keep links to the instance changelog across the web app and shared views.
// The native desktop updater uses the upstream release changelog.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("..", import.meta.url));

// Matches the URL itself and the constant upstream builds it from.
const UPSTREAM_LINK = "multica\\.ai(/[A-Za-z-]+)?/changelog|CHANGELOG_URL";
const DESKTOP_UPDATER = "apps/desktop/src/renderer/src/components/update-notification.tsx";

function search(pattern) {
  try {
    return execFileSync(
      "git",
      ["grep", "-nE", pattern, "--", "apps", "packages", ":!*.test.*", `:!${DESKTOP_UPDATER}`],
      { cwd: root, encoding: "utf8" },
    );
  } catch (error) {
    if (error.status === 1) return ""; // git grep: no match
    throw error;
  }
}

test("instance changelog links stay local outside the native desktop updater", () => {
  assert.equal(search(UPSTREAM_LINK), "", "Use CHANGELOG_PATH with useNavigation().getShareableUrl()");
});
