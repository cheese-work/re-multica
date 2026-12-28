// Every vitest run in this repo must have a worker ceiling. Without one vitest
// starts one worker per CPU thread: 87 workers filled an 88-thread host
// (RC-716, 26 Dec 2026).
import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const CAP =
  "maxWorkers: Math.max(1, Math.min(8, availableParallelism() - 1)),";

const workspaces = ["apps", "packages"].flatMap((group) =>
  readdirSync(path.join(root, group), { withFileTypes: true })
    .filter((entry) => entry.isDirectory())
    .map((entry) => path.join(group, entry.name)),
);

const usesVitest = workspaces.filter((dir) => {
  const manifest = path.join(root, dir, "package.json");
  if (!existsSync(manifest)) return false;
  const { scripts = {} } = JSON.parse(readFileSync(manifest, "utf8"));
  return Object.values(scripts).some((script) => /\bvitest\b/.test(script));
});

test("finds the vitest workspaces", () => {
  assert.ok(usesVitest.includes(path.join("packages", "views")));
});

for (const dir of usesVitest) {
  test(`${dir} caps its vitest workers`, () => {
    const file = path.join(root, dir, "vitest.config.ts");
    assert.ok(existsSync(file), `${dir} needs a vitest.config.ts with: ${CAP}`);
    const config = readFileSync(file, "utf8");
    assert.match(config, /import \{ availableParallelism \} from "node:os";/);
    assert.ok(config.includes(`\n    ${CAP}\n`), `${dir}: put this under test: ${CAP}`);
  });
}
