import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { additiveSQL } from "./cd-deploy.mjs";

for (const name of ["990035_search_fold", "990036_comment_search_fold_index"]) {
  test(`${name} is compatible with scheduled deploy and rollback`, () => {
    const sql = readFileSync(new URL(`../server/migrations/${name}.up.sql`, import.meta.url), "utf8");
    assert.equal(additiveSQL(sql), true);
    // These statements require a reviewed claim, not the plain SQL allowlist.
    assert.equal(additiveSQL(sql.replace(/^-- old-version-safe:[^\n]*\n/, "")), false);
  });
}
