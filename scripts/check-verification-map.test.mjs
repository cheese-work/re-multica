import { test } from "node:test";
import assert from "node:assert/strict";
import { copyFileSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawnSync } from "node:child_process";

test("verification map ignores unrelated specs but rejects missing named sources", () => {
  const root = mkdtempSync(join(tmpdir(), "verification-map-"));
  const put = (path, text = "") => {
    const target = join(root, path);
    mkdirSync(join(target, ".."), { recursive: true });
    writeFileSync(target, text);
  };
  const run = (...args) => spawnSync(process.execPath, [join(root, "scripts/check-verification-map.mjs"), ...args], { encoding: "utf8" });
  const page = "apps/web/app/[workspaceSlug]/(dashboard)/issues/page.tsx";
  try {
    put("scripts/check-verification-map.mjs");
    copyFileSync(new URL("./check-verification-map.mjs", import.meta.url), join(root, "scripts/check-verification-map.mjs"));
    put(page);
    put("e2e/issues.spec.ts");
    put(".claude/skills/verify-re-multica/features.json", JSON.stringify([
      { page, enter: "Work → Issues", selector: "role=heading", configuration: "English", seed: null, specs: ["issues.spec.ts"] },
    ]));
    assert.equal(run("--write").status, 0);
    assert.equal(run().status, 0, "baseline is valid");
    put("e2e/unrelated-new.spec.ts");
    const added = run();
    assert.equal(added.status, 0, added.stderr);
    rmSync(join(root, "e2e/unrelated-new.spec.ts"));
    assert.equal(run().status, 0, "removing an unrelated spec is also valid");
    rmSync(join(root, "e2e/issues.spec.ts"));
    const missingSpec = run();
    assert.equal(missingSpec.status, 1);
    assert.match(missingSpec.stderr, /Missing E2E spec: issues.spec.ts/);
    put("e2e/issues.spec.ts");
    rmSync(join(root, page));
    const missingPage = run();
    assert.equal(missingPage.status, 1);
    assert.match(missingPage.stderr, /Missing main route:/);
    put(page);
    assert.equal(run().status, 0, "restored named sources are valid");
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
