#!/usr/bin/env node
// Validates the fork ledger (FORK-FEATURES.md plus one file per newer change in
// fork-features/): every fork change has a status, an Architecture C verdict and
// the four retirement fields, and no unit is counted twice. Prints the public
// share, which is computed so that no entry has to edit a shared total.
// Usage: node scripts/check-fork-features.mjs [path] [--base <ref>]
// With --base, each entry file added or changed since that ref must also say
// what upstream already has:
//   - **Upstream checked:** <upstream main sha> <YYYY-MM-DD>; nearest: <link | none (searched: terms)>; lacks: <text>
import { execFileSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

const STATUSES = new Set(["planned", "delivered", "retired"]);
const FIELDS = ["Gap", "Reproduce", "Retire when", "Rollback"];
const LIMIT = 33;
const CHECKED = /^[0-9a-f]{40} (\d{4}-\d{2}-\d{2}); nearest: (https:\/\/\S+|none \(searched: [^)]+\)); lacks: \S.*$/;

// One feature is one unit: the same name may not appear twice in or across tables.
const unitKey = (name) => name.toLowerCase().replace(/[`*_]/g, "").replace(/[^a-z0-9@]+/g, " ").trim();
const isVerdict = (v) => ["public", "private-config", "drop"].includes(v) || /^plugin-[a-z0-9-]+$/.test(v);

function tableAfter(text, heading) {
  const start = text.indexOf(`\n## ${heading}\n`);
  if (start < 0) return null;
  const body = text.slice(start + heading.length + 5).split(/\n## /)[0];
  const lines = body.split("\n").filter((l) => l.startsWith("|"));
  const cells = (l) => l.slice(1, -1).split("|").map((c) => c.trim());
  return { header: lines.length ? cells(lines[0]) : [], rows: lines.slice(2).map(cells), body };
}

// readEntries returns the per-change files that sit next to the ledger.
export function readEntries(ledgerPath) {
  const dir = join(dirname(ledgerPath), "fork-features");
  if (!existsSync(dir)) return [];
  return readdirSync(dir)
    .filter((f) => f.endsWith(".md") && f !== "README.md")
    .sort()
    .map((f) => ({ name: f.slice(0, -3), body: readFileSync(join(dir, f), "utf8") }));
}

export function featureShare(text, entries = []) {
  const rows = tableAfter(text, "Ledger")?.rows ?? [];
  const verdicts = [...rows.map((r) => r[3]), ...entries.map((e) => field(e.body, "Verdict"))];
  const units = verdicts.length + (tableAfter(text, "Classified, not carried")?.rows.length ?? 0);
  const planned = verdicts.filter((v) => v === "public").length;
  const pct = units ? (100 * planned) / units : 0;
  return `${planned} public / ${units} classified = ${pct.toFixed(1)}% (${pct < LIMIT ? "pass" : "revisit"})`;
}

function field(body, name) {
  return body.match(new RegExp(`^- \\*\\*${name}:\\*\\* *(.*)$`, "m"))?.[1].trim() ?? "";
}

// touchedEntries names the entry files added or changed between base and HEAD.
export function touchedEntries(ledgerPath, base) {
  const out = execFileSync(
    "git",
    ["-C", dirname(ledgerPath), "diff", "--name-only", "--relative", "--diff-filter=d", "-z", `${base}...HEAD`, "--", "fork-features"],
    { encoding: "utf8" },
  );
  return new Set(out.split("\0").filter((f) => f.endsWith(".md") && !f.endsWith("/README.md")).map((f) => f.slice("fork-features/".length, -3)));
}

const isChecked = (value) => {
  const date = value.match(CHECKED)?.[1];
  return Boolean(date) && new Date(`${date}T00:00:00Z`).toJSON()?.startsWith(date) === true;
};

export function checkLedger(text, entries = [], touched = new Set()) {
  const errors = [];
  const ledger = tableAfter(text, "Ledger");
  if (!ledger || ledger.header.join("|") !== "ID|Change|Status|Verdict|PR") {
    return ["Ledger table missing or header is not | ID | Change | Status | Verdict | PR |"];
  }
  if (ledger.rows.length === 0) errors.push("Ledger has no rows");
  const ids = new Set();
  const names = new Map();
  const claim = (name, owner) => {
    const key = unitKey(name);
    if (names.has(key)) errors.push(`${owner}: "${name}" is already counted as ${names.get(key)}`);
    else names.set(key, owner);
  };
  const checkRow = ([id, change, status, verdict, pr], section) => {
    if (ids.has(id)) errors.push(`${id}: duplicate row`);
    ids.add(id);
    if (!change) errors.push(`${id}: empty change`);
    else claim(change, id);
    if (!STATUSES.has(status)) errors.push(`${id}: status must be planned, delivered or retired`);
    if (!isVerdict(verdict)) errors.push(`${id}: verdict must be public, private-config, plugin-<name> or drop`);
    if (status === "planned" && pr !== "—") errors.push(`${id}: a planned row cannot cite a PR`);
    if (status !== "planned" && !/^#\d+$/.test(pr ?? "")) errors.push(`${id}: ${status} row needs a merged PR number`);
    if (!section) {
      errors.push(`${id}: missing "### ${id} · ..." section`);
      return;
    }
    for (const name of FIELDS) {
      if (!field(section, name)) errors.push(`${id}: missing ${name}`);
    }
  };

  for (const row of ledger.rows) {
    const [id] = row;
    if (!/^S\d+[a-z]?(-\d+)?$/.test(id ?? "")) errors.push(`Bad row ID: ${id}`);
    checkRow(row, text.split(`\n### ${id} · `)[1]?.split(/\n#{2,3} /)[0]);
  }

  for (const [, id] of text.matchAll(/^### (\S+) · /gm)) {
    if (!ids.has(id)) errors.push(`${id}: section has no ledger row`);
  }

  for (const { name, body } of entries) {
    if (!/^[a-z0-9]+(-[a-z0-9]+)*$/.test(name)) errors.push(`fork-features/${name}.md: name must be lower-case words joined by "-"`);
    const change = body.match(/^### (\S+) · (.*)$/m);
    if (change?.[1] !== name) errors.push(`fork-features/${name}.md: heading must be "### ${name} · <change>"`);
    checkRow([name, change?.[2].trim() ?? "", field(body, "Status"), field(body, "Verdict"), field(body, "PR")], body);
    if (touched.has(name) && !isChecked(field(body, "Upstream checked"))) {
      errors.push(`fork-features/${name}.md: needs "- **Upstream checked:** <40-char upstream sha> <YYYY-MM-DD>; nearest: <link | none (searched: terms)>; lacks: <text>"`);
    }
  }

  const carried = tableAfter(text, "Classified, not carried");
  for (const [unit, verdict] of carried?.rows ?? []) {
    if (!unit || !isVerdict(verdict) || verdict === "public") errors.push(`Classified unit "${unit}" needs a non-public verdict`);
    if (unit) claim(unit, "a classified unit");
  }

  return errors;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const { values, positionals } = parseArgs({ options: { base: { type: "string" } }, allowPositionals: true });
  const path = positionals[0] ?? fileURLToPath(new URL("../FORK-FEATURES.md", import.meta.url));
  let text;
  try {
    text = readFileSync(path, "utf8");
  } catch {
    console.error(`${path}: not found`);
    process.exit(1);
  }
  const entries = readEntries(path);
  const errors = checkLedger(text, entries, values.base ? touchedEntries(path, values.base) : undefined);
  for (const e of errors) console.error(e);
  if (errors.length) process.exit(1);
  console.log(`${path}: ok, feature rows ${featureShare(text, entries)}`);
}
