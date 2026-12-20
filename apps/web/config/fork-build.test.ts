// @vitest-environment node
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { forkBuildEnv } from "./fork-build";

const dir = mkdtempSync(join(tmpdir(), "fork-build-"));
const file = (name: string, text: string) => {
  writeFileSync(join(dir, name), text);
  return join(dir, name);
};
const LOG = { schema: 1, head: { sha: "b".repeat(40), version: "0.17.0-20261221-0040" }, entries: [] };

// next.config inlines these at build time, so a standalone server or Docker
// image needs no file at runtime.
describe("forkBuildEnv", () => {
  it("inlines the generated changelog and its build stamp", () => {
    expect(forkBuildEnv(file("ok.json", JSON.stringify(LOG)))).toEqual({
      FORK_CHANGELOG: JSON.stringify(LOG),
      FORK_BUILD: "0.17.0-20261221-0040 · bbbbbbb",
    });
  });

  it("inlines nothing for a missing, malformed or unknown-schema file", () => {
    const none = { FORK_CHANGELOG: "", FORK_BUILD: "" };
    expect(forkBuildEnv(join(dir, "missing.json"))).toEqual(none);
    expect(forkBuildEnv(file("bad.json", "{"))).toEqual(none);
    expect(forkBuildEnv(file("v2.json", JSON.stringify({ ...LOG, schema: 2 })))).toEqual(none);
  });
});
