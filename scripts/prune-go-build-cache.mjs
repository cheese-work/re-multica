#!/usr/bin/env node
// Match Go's one-hour cache mtime refresh window, pruning compiler objects only.
import { lstatSync, readdirSync, rmSync, statSync, utimesSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

export function markGoCacheEpoch(file) {
  writeFileSync(file, "");
  const epoch = new Date(Date.now() - 60 * 60 * 1000);
  utimesSync(file, epoch, epoch);
}

export function pruneGoBuildCache(cacheDir, epochMs) {
  if (!Number.isFinite(epochMs)) throw new Error("Invalid cache epoch");
  let removed = 0;
  for (const prefix of readdirSync(cacheDir, { withFileTypes: true })) {
    if (!/^[a-f0-9]{2}$/.test(prefix.name) || prefix.isSymbolicLink() || !prefix.isDirectory()) continue;
    const dir = join(cacheDir, prefix.name);
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (!/^[a-f0-9]{64}-[ad]$/.test(entry.name) || entry.isSymbolicLink()) continue;
      const path = join(dir, entry.name);
      if (lstatSync(path).mtimeMs > epochMs) continue;
      // Executable -d entries can be directories; metadata and unknown files
      // are deliberately left alone. Never follow a cache directory junction.
      rmSync(path, { recursive: true, force: true, maxRetries: 2 });
      removed++;
    }
  }
  return removed;
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const [first, second, ...extra] = process.argv.slice(2);
  if (!first || !second || extra.length) {
    console.error("Usage: prune-go-build-cache.mjs --mark <epoch-file> | <cache-dir> <epoch-file>");
    process.exit(2);
  }
  if (first === "--mark") {
    markGoCacheEpoch(second);
  } else {
    const removed = pruneGoBuildCache(first, statSync(second).mtimeMs);
    console.log(`Removed ${removed} stale Go compiler cache entries`);
  }
}
