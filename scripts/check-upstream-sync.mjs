#!/usr/bin/env node
// Lists places where an upstream merge can break a fork feature without a
// conflict, because upstream added code that a fork rule has to cover. It
// informs and never blocks. Signals, measured on the v0.17.1 and v0.17.2 merges:
//   pattern  a config file upstream changed no longer matches files the fork added
//   column   upstream code writes a column that a function the fork changed writes
//   name     upstream code uses a rare string (command, variable, status) that the
//            fork's code also uses
// Upstream code that the head changed is skipped: adapting it clears the item.
//
// Usage: node scripts/check-upstream-sync.mjs [--base origin/main] [--head HEAD]
//   --find only prints sync=true or sync=false and reads no file content
//   Replay a merge: --fork <commit> --upstream <commit> --head <commit or tree>

import { execFileSync } from "node:child_process";
import { appendFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
import { parseArgs } from "node:util";

const [LEDGER, QUERIES] = ["FORK-FEATURES.md", "server/pkg/db/queries/"];
const MAX_ITEMS = 20;
// ponytail: matched by text, not parsed. A name in more base files is too common.
const MAX_BASE_FILES = 2;

const CODE = /\.(go|sql|tsx?|mjs|sh)$/;
const NOT_CODE = /_test\.go$|\.(test|spec)\.|\.sql\.go$|__tests__|testdata|fixtures|(^|\/)(generated|locales|i18n|migrations|e2e)\/|^apps\/docs\//;
const CONFIG = /\.(ya?ml|jsonc?|toml|mk|mjs|cjs|sh|\w*ignore)$|(Makefile|Dockerfile)[^/]*$/;
const NOT_CONFIG = /locales\/|pnpm-lock|^apps\/docs\/content\/|testdata|\.test\./;
const START = [
  [/\.go$/, /^func (?:\([^)]*\) )?(\w+)/],
  [/\.sql$/, /^-- name: (\w+)/],
  [/\.sh$/, /^(\w+)\(\)/],
  [/./, /^(?:export )?(?:default )?(?:async )?(?:function|const|class) (\w+)/],
];

const isCode = (file) => CODE.test(file) && !NOT_CODE.test(file);
const uncomment = (text) => text.replace(/^\s*(\/\/|--|\*|#).*$/gm, "");
const longest = (text) => text.split("\n").reduce((a, b) => (b.trim().length > a.length ? b.trim() : a), "");
const group = (map, key, value) => map.set(key, [...(map.get(key) ?? []), value]);

// Top-level functions, declarations or named queries: name -> { line, body }.
function blocks(file, text) {
  const start = START.find(([type]) => type.test(file))[1];
  const found = new Map();
  let current = null;
  text.split("\n").forEach((line, index) => {
    const name = line.match(start)?.[1];
    if (name) found.set(name, (current = { line: index + 1, body: "" }));
    if (current && line.trim()) current.body += `${line}\n`;
    if (line === "}" && file.endsWith(".go")) current = null;
  });
  return found;
}

const stringsIn = (text) =>
  new Set([...uncomment(text).matchAll(/"([\w./-]{2,60})"|'([\w./-]{2,60})'/g)].map((m) => m[1] ?? m[2]).filter((s) => /[A-Za-z]{2}/.test(s)));

function writtenColumns(sql) {
  const columns = new Set();
  for (const [, table, set] of uncomment(sql).matchAll(/UPDATE\s+(\w+)(?:\s+(?:AS\s+)?\w+)?\s+SET\s+([\s\S]*?)(?=\bWHERE\b|\bFROM\b|\bRETURNING\b|$)/gi)) {
    for (const [, column] of set.matchAll(/(?:^|,)\s*(\w+)\s*=/g)) {
      if (!["updated_at", "revision"].includes(column)) columns.add(`${table}.${column}`);
    }
  }
  return columns;
}

function globToRegExp(glob) {
  const source = glob
    .replace(/[.+^$()|]/g, "\\$&")
    .replace(/\*\*\/?|\*|\?/g, (star) => (star === "*" ? "[^/]*" : star === "?" ? "." : ".*"))
    .replace(/\{([^}]*)\}/g, (_, list) => `(${list.split(",").join("|")})`);
  try { return new RegExp(`^${source}${glob.endsWith("/") ? "" : "(/|$)"}`); } catch { return /$^/; }
}

export function checkSync({ fork, upstream, head, cwd = process.cwd() }) {
  const run = (args, input) => execFileSync("git", args, { cwd, input, maxBuffer: 2 ** 30 });
  const lines = (...args) => run(args).toString().split("\n").filter(Boolean);
  const read = (ref, files) => {
    const out = new Map();
    if (!files.length) return out;
    const data = run(["cat-file", "--batch"], files.map((file) => `${ref}:${file}\n`).join(""));
    let at = 0;
    for (const file of files) {
      const end = data.indexOf(10, at);
      const size = data.toString("utf8", at, end).match(/ blob (\d+)$/)?.[1];
      at = end + 1;
      if (!size) continue;
      out.set(file, data.toString("utf8", at, (at += Number(size))));
      at += 1;
    }
    return out;
  };
  const base = lines("merge-base", fork, upstream)[0];
  const changed = (ref, ...flags) => lines("diff", "--no-renames", "--name-only", ...flags, base, ref);
  // Functions a side added or changed, with only the lines it added.
  const changedBlocks = (ref) => {
    const files = changed(ref).filter(isCode);
    const [before, after] = [read(base, files), read(ref, files)];
    return [...after].flatMap(([file, text]) => {
      const old = blocks(file, before.get(file) ?? "");
      return [...blocks(file, text)].filter(([name, block]) => old.get(name)?.body !== block.body).map(([name, block]) => {
        const known = new Set(old.get(name)?.body.split("\n"));
        return { file, name, ...block, added: block.body.split("\n").filter((l) => !known.has(l)).join("\n") };
      });
    });
  };

  const forkBlocks = changedBlocks(fork);
  const upstreamBlocks = changedBlocks(upstream);
  const headBlocks = new Map([...read(head, [...new Set(upstreamBlocks.map((b) => b.file))])].map(([f, text]) => [f, blocks(f, text)]));
  const untouched = upstreamBlocks.map((b) => ({ ...b, now: headBlocks.get(b.file)?.get(b.name) })).filter((b) => b.now?.body === b.body);

  // The fork commit that added the text, with the ledger row it added, if any.
  const feature = (file, text) => {
    const log = lines("log", "--reverse", "--format=%h %s", ...(text ? [`-S${text}`] : []), `${base}..${fork}`, "--", file);
    if (!log.length) return `no S-number (${file})`;
    const [, commit, subject] = log[0].match(/^(\S+) (.*)/);
    const rows = run(["show", "--format=", commit, "--", LEDGER, "fork-features"]).toString().matchAll(/^\+### (\S+) · /gm);
    return `${[...rows].map(([, id]) => id).join(", ") || "no S-number"} (${subject})`;
  };

  const items = [];
  const added = changed(fork, "--diff-filter=A");
  const all = lines("ls-tree", "-r", "--name-only", head);
  const configs = changed(upstream).filter((file) => CONFIG.test(file) && !NOT_CONFIG.test(file));
  const configBefore = read(base, configs);
  for (const [file, text] of read(head, configs)) {
    const dir = file.slice(0, file.lastIndexOf("/") + 1);
    const patterns = (source) => [...uncomment(source).matchAll(/[\w.@*[\]{}?-]*\/[\w.@*[\]{}?/,-]*/g)].map(([p]) => p.replace(/^(\.?\/)+/, "")).filter((p) => p.length > 3).map(globToRegExp);
    const matches = (list, path) => list.some((p) => p.test(path) || (path.startsWith(dir) && p.test(path.slice(dir.length))));
    const now = patterns(text);
    const lost = patterns(configBefore.get(file) ?? "").filter((p) => !now.some((n) => n.source === p.source));
    // A suffix no pattern takes any more, such as .down.sql, was left out on purpose.
    const suffix = (path) => path.slice(path.lastIndexOf("/") + 1).replace(/^[^.]*/, "");
    const covered = new Set(all.filter((path) => matches(lost, path) && matches(now, path)).map(suffix));
    const missed = added.filter((path) => covered.has(suffix(path)) && matches(lost, path) && !matches(now, path));
    if (missed.length) {
      const old = new Set(configBefore.get(file)?.split("\n"));
      items.push({ file, line: text.split("\n").findIndex((l) => l.trim() && !old.has(l)) + 1, signal: "pattern", feature: feature(missed[0]), check: `its new patterns skip ${missed.length} file(s) the fork added, such as ${missed[0]}. Check that they are still read.` });
    }
  }

  const written = new Map();
  for (const ref of [upstream, fork]) {
    for (const [file, text] of read(ref, lines("ls-tree", "-r", "--name-only", ref, QUERIES))) {
      for (const [name, { body }] of blocks(file, text)) written.set(name, new Set([...(written.get(name) ?? []), ...writtenColumns(body)]));
    }
  }
  const columnsOf = (text) => new Set([...uncomment(text).matchAll(/\.(\w+)\(/g)].flatMap(([, call]) => [...(written.get(call) ?? [])]));
  const baseFiles = new Map();
  for (const text of read(base, lines("ls-tree", "-r", "--name-only", base).filter(isCode)).values()) for (const name of stringsIn(text)) baseFiles.set(name, (baseFiles.get(name) ?? 0) + 1);
  for (const [signal, forkKeys, keys, advice] of [
    ["column", (b) => columnsOf(b.body), (b) => columnsOf(b.added), "Check that it follows the fork's rule for that column."],
    ["name", (b) => stringsIn(b.added), (b) => [...stringsIn(b.added)].filter((n) => (baseFiles.get(n) ?? 0) <= MAX_BASE_FILES), "Check that the fork's rule covers this path too."],
  ]) {
    const owners = new Map();
    for (const block of forkBlocks) for (const key of forkKeys(block)) group(owners, key, block);
    const byFile = new Map();
    for (const block of untouched) {
      const shared = [...keys(block)].filter((key) => owners.has(key));
      if (shared.length) group(byFile, block.file, { ...block, shared });
    }
    for (const [file, found] of byFile) {
      const shared = [...new Set(found.flatMap((b) => b.shared))].sort((a, b) => owners.get(a).length - owners.get(b).length);
      const from = [...new Set(shared.map((key) => owners.get(key)[0]))].slice(0, 2);
      const functions = found.map((b) => `${b.name}:${b.now.line}`).join(", ");
      items.push({ file, line: found[0].now.line, signal, functions: found.map((b) => b.name), feature: [...new Set(from.map((b) => feature(b.file, signal === "name" ? shared.find((key) => owners.get(key)[0] === b) : longest(b.added))))].join("; "), check: `${functions} ${signal === "name" ? "uses" : "writes"} ${shared.slice(0, 3).join(", ")}, like the fork's ${from.map((b) => `${b.name} (${b.file})`).join(" and ")}. ${advice}` });
    }
  }
  return items;
}

function report(items, title) {
  const shown = items.slice(0, MAX_ITEMS).map((item, i) => `${i + 1}. \`${item.file}:${item.line}\` [${item.signal}] ${item.feature}: ${item.check}`);
  const more = items.length > MAX_ITEMS ? [`${items.length - MAX_ITEMS} more item(s) not shown.`] : [];
  return [`## Upstream sync check: ${title}`, items.length ? "Read each item. Adapt the code or note why it is fine." : "No item found. This does not prove that nothing broke.", "", ...shown, ...more, ""].join("\n");
}

function main() {
  const { values } = parseArgs({ options: { base: { type: "string", default: "origin/main" }, head: { type: "string", default: "HEAD" }, fork: { type: "string" }, upstream: { type: "string" }, find: { type: "boolean" } } });
  const git = (...args) => execFileSync("git", args, { encoding: "utf8" }).trim();
  let syncs = [[values.fork, values.upstream]];
  if (!values.fork) {
    // Only the fork's own trees hold the ledger, so a parent without it is upstream's.
    const isFork = (ref) => git("ls-tree", ref, LEDGER) !== "";
    syncs = git("rev-list", "--merges", "--parents", `${values.base}..${values.head}`).split("\n").filter(Boolean)
      .map((line) => line.split(" ").slice(1)).filter(([ours, theirs]) => isFork(ours) && !isFork(theirs));
  }
  if (values.find) return console.log(`sync=${syncs.length > 0}`);
  if (!syncs.length) return console.log("No upstream merge in this range.");
  for (const [fork, upstream] of syncs) {
    const text = report(checkSync({ fork, upstream, head: values.head }), `${upstream.slice(0, 9)} into ${fork.slice(0, 9)}`);
    console.log(text);
    if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, text);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main();
