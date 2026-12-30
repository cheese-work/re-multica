import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import test from "node:test";

const repo = resolve(import.meta.dirname, "..");
const guard = join(repo, "scripts/check-test-clock.mjs");
const packageManager = JSON.parse(readFileSync(join(repo, "package.json"), "utf8")).packageManager;

test("deadline replay rejects expired fixtures and respects explicit clocks", (t) => {
  const root = mkdtempSync(join(tmpdir(), "test-clock-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const core = join(root, "packages/core");
  mkdirSync(core, { recursive: true });
  symlinkSync(join(repo, "packages/core/node_modules"), join(core, "node_modules"), "dir");
  symlinkSync(join(repo, "scripts"), join(root, "scripts"), "dir");
  writeFileSync(join(root, "package.json"), JSON.stringify({ private: true, packageManager }));
  writeFileSync(join(root, "pnpm-workspace.yaml"), "packages:\n  - packages/*\n");
  writeFileSync(join(core, "package.json"), '{"name":"@multica/core","type":"module"}');
  writeFileSync(join(core, "vitest.config.ts"), "export default { test: { globals: true } };\n");
  const git = spawnSync("git", ["init", "-q"], { cwd: root, encoding: "utf8" });
  assert.ifError(git.error);
  assert.equal(git.status, 0, git.stderr);

  function write(name, body) {
    writeFileSync(join(core, `${name}.test.ts`), body);
  }
  const futureSnooze = (name, setup, fixture) => `
    ${setup}
    it("${name}", () => {
      const item = { snoozed_until: ${fixture} };
      expect(Date.parse(item.snoozed_until)).toBeGreaterThan(Date.now());
    });
  `;
  write("pre-188", futureSnooze("pre-188 fixture", "", '"2026-12-25T09:00:00Z"'));
  write("pr-188", futureSnooze("PR 188 relative fixture", "", "new Date(Date.now() + 86_400_000).toISOString()"));
  write("constant", futureSnooze("deadline stored in a constant", 'const FUTURE = "2127-03-01T09:00:00Z";', "FUTURE"));
  write("due-date", `
    it("fixed due_date", () => {
      const issue = { due_date: "2027-03-01" };
      expect(Date.parse(issue.due_date)).toBeGreaterThan(Date.now());
    });
  `);
  write("before-all", `
    beforeAll(() => {
      vi.useFakeTimers({ toFake: ["Date"] });
      vi.setSystemTime(new Date("2026-12-24T12:00:00Z"));
    });
    afterAll(() => vi.useRealTimers());
    ${futureSnooze("beforeAll clock on first test", "", '"2026-12-25T09:00:00Z"')}
    ${futureSnooze("beforeAll clock on second test", "", '"2026-12-25T09:00:00Z"')}
  `);
  write("historical", `
    it("formats a fixed date", () => {
      expect(new Date("2027-03-01").toISOString()).toBe("2027-03-01T00:00:00.000Z");
    });
  `);

  function run(...paths) {
    const result = spawnSync(process.execPath, [guard, ...paths], {
      cwd: root, encoding: "utf8", env: { ...process.env, NO_COLOR: "1", FORCE_COLOR: "0" },
    });
    assert.ifError(result.error);
    return { status: result.status, output: result.stdout + result.stderr };
  }
  const red = run();
  assert.equal(red.status, 1, red.output);
  for (const name of ["pre-188 fixture", "deadline stored in a constant", "fixed due_date"]) {
    assert.match(red.output, new RegExp(`FAIL[^\\n]*${name}`), red.output);
  }
  assert.match(red.output, /Tests\s+3 failed\s+\|\s+3 passed/, red.output);

  const green = run("packages/core/pr-188.test.ts", "packages/core/before-all.test.ts", "packages/core/historical.test.ts");
  assert.equal(green.status, 0, green.output);
  assert.match(green.output, /Tests\s+4 passed/, green.output);
});
