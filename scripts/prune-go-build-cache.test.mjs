import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, rmSync, statSync, symlinkSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { markGoCacheEpoch, pruneGoBuildCache } from "./prune-go-build-cache.mjs";

const cli = fileURLToPath(new URL("./prune-go-build-cache.mjs", import.meta.url));
function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), "go-cache-prune-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const cache = join(dir, "cache");
  mkdirSync(cache);
  const put = (hex, kind, directory = false) => {
    const path = join(cache, hex.slice(0, 2), `${hex}-${kind}`);
    mkdirSync(join(cache, hex.slice(0, 2)), { recursive: true });
    if (directory) {
      mkdirSync(path);
      writeFileSync(join(path, "fixture.exe"), "binary");
    } else writeFileSync(path, "object");
    return path;
  };
  const old = (path) => {
    const stamp = new Date(Date.now() - 2 * 60 * 60 * 1000);
    utimesSync(path, stamp, stamp);
    return path;
  };
  return { dir, cache, put, old };
}

test("pruning removes only stale Go objects, including executable directories", (t) => {
  const { dir, cache, put, old } = fixture(t);
  const staleAction = old(put("a".repeat(64), "a"));
  const staleExecutable = old(put("b".repeat(64), "d", true));
  const current = put("d".repeat(64), "d");
  const metadata = join(cache, "trim.txt");
  writeFileSync(metadata, "cache metadata");
  old(metadata);
  const unknown = join(cache, "aa", "keep-me");
  writeFileSync(unknown, "not a Go object");
  old(unknown);
  const outside = join(dir, "modules");
  mkdirSync(outside);
  const module = join(outside, `${"c".repeat(64)}-a`);
  writeFileSync(module, "module archive");
  old(module);
  symlinkSync(outside, join(cache, "cc"), "junction");
  const epoch = join(dir, "epoch");
  markGoCacheEpoch(epoch);
  assert.equal(pruneGoBuildCache(cache, statSync(epoch).mtimeMs), 2);
  assert.ok(!existsSync(staleAction));
  assert.ok(!existsSync(staleExecutable));
  for (const retained of [current, metadata, unknown, module]) assert.ok(existsSync(retained), retained);
});

test("CLI marks a one-hour epoch and refuses a missing marker without deleting", (t) => {
  const { dir, cache, put, old } = fixture(t);
  const stale = old(put("a".repeat(64), "d"));
  const epoch = join(dir, "epoch");
  const bad = spawnSync(process.execPath, [cli, cache, epoch]);
  assert.notEqual(bad.status, 0);
  assert.ok(existsSync(stale));
  const start = Date.now();
  assert.equal(spawnSync(process.execPath, [cli, "--mark", epoch]).status, 0);
  const marked = statSync(epoch).mtimeMs;
  assert.ok(marked >= start - 3600000 - 1000 && marked <= Date.now() - 3600000 + 1000);
  const pruned = spawnSync(process.execPath, [cli, cache, epoch], { encoding: "utf8" });
  assert.equal(pruned.status, 0, pruned.stderr);
  assert.match(pruned.stdout, /Removed 1 stale Go compiler cache entries/);
  assert.ok(!existsSync(stale));
});
