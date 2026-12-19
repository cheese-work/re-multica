#!/usr/bin/env node
// Validates FORK-FEATURES.md: every fork change has a status, an Architecture C
// verdict, the four retirement fields, and public-share ratios derived from
// unique units with individual verdicts. Groups without such a table must
// report gap. Usage: node scripts/check-fork-features.mjs [path]
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const STATUSES = new Set(["planned", "delivered", "retired"]);
const FIELDS = ["Gap", "Reproduce", "Retire when", "Rollback"];
const GROUPS = ["Feature rows", "PRs", "Tree entries", "Clusters"];
const LIMIT = 33;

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

export function checkLedger(text) {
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
  for (const [id, change, status, verdict, pr] of ledger.rows) {
    if (!/^S\d+[a-z]?(-\d+)?$/.test(id ?? "")) errors.push(`Bad row ID: ${id}`);
    if (ids.has(id)) errors.push(`${id}: duplicate row`);
    ids.add(id);
    if (!change) errors.push(`${id}: empty change`);
    else claim(change, id);
    if (!STATUSES.has(status)) errors.push(`${id}: status must be planned, delivered or retired`);
    if (!isVerdict(verdict)) errors.push(`${id}: verdict must be public, private-config, plugin-<name> or drop`);
    if (status === "planned" && pr !== "—") errors.push(`${id}: a planned row cannot cite a PR`);
    if (status !== "planned" && !/^#\d+$/.test(pr ?? "")) errors.push(`${id}: ${status} row needs a merged PR number`);
    const section = text.split(`\n### ${id} · `)[1]?.split(/\n#{2,3} /)[0];
    if (!section) {
      errors.push(`${id}: missing "### ${id} · ..." section`);
      continue;
    }
    for (const field of FIELDS) {
      const m = section.match(new RegExp(`^- \\*\\*${field}:\\*\\* *(.*)$`, "m"));
      if (!m || !m[1].trim()) errors.push(`${id}: missing ${field}`);
    }
  }

  for (const [, id] of text.matchAll(/^### (\S+) · /gm)) {
    if (!ids.has(id)) errors.push(`${id}: section has no ledger row`);
  }

  const carried = tableAfter(text, "Classified, not carried");
  for (const [unit, verdict] of carried?.rows ?? []) {
    if (!unit || !isVerdict(verdict) || verdict === "public") errors.push(`Classified unit "${unit}" needs a non-public verdict`);
    if (unit) claim(unit, "a classified unit");
  }

  const arch = tableAfter(text, "Architecture C check");
  if (!arch) return [...errors, "Architecture C check table missing"];
  const seen = arch.rows.map((r) => r[0]);
  if (seen.join("|") !== GROUPS.join("|")) errors.push(`Architecture C groups must be ${GROUPS.join(", ")} in order`);
  for (const [group, , delivered, planned, classified, ratio, result] of arch.rows) {
    if (!/^\d+$/.test(delivered) || !/^\d+$/.test(planned)) {
      errors.push(`${group}: public counts must be integers`);
      continue;
    }
    if (Number(delivered) > Number(planned)) errors.push(`${group}: delivered exceeds planned`);
    if (classified === "gap") {
      if (ratio !== "gap" || result !== "gap") errors.push(`${group}: a gap denominator needs gap ratio and result`);
      continue;
    }
    if (group !== "Feature rows") {
      errors.push(`${group}: no table gives each unit a verdict, so classified, ratio and result must be gap`);
      continue;
    }
    if (!/^\d+$/.test(classified) || Number(classified) < Number(planned)) {
      errors.push(`${group}: classified must be an integer no smaller than public planned`);
      continue;
    }
    const pct = (100 * Number(planned)) / Number(classified);
    const want = `${pct.toFixed(1)}%`;
    if (ratio !== want) errors.push(`${group}: ratio is ${ratio}, counts give ${want}`);
    const verdict = pct < LIMIT ? "pass" : "revisit";
    if (result !== verdict) errors.push(`${group}: result is ${result}, counts give ${verdict}`);
  }
  if (group(arch, "Feature rows")?.[4] === "gap") errors.push("Feature rows: counts come from the tables, so they cannot be gap");
  else if (group(arch, "Feature rows")) {
    const publicRows = ledger.rows.filter((r) => r[3] === "public").length;
    const delivered = ledger.rows.filter((r) => r[3] === "public" && r[2] === "delivered").length;
    const total = names.size;
    const [, , d, p, c] = group(arch, "Feature rows");
    if (Number(p) !== publicRows || Number(d) !== delivered || Number(c) !== total) {
      errors.push(`Feature rows must be ${delivered} delivered / ${publicRows} planned / ${total} classified, from the tables`);
    }
  }
  return errors;
}

function group(arch, name) {
  return arch.rows.find((r) => r[0] === name);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const path = process.argv[2] ?? fileURLToPath(new URL("../FORK-FEATURES.md", import.meta.url));
  let text;
  try {
    text = readFileSync(path, "utf8");
  } catch {
    console.error(`${path}: not found`);
    process.exit(1);
  }
  const errors = checkLedger(text);
  for (const e of errors) console.error(e);
  if (errors.length) process.exit(1);
  console.log(`${path}: ok`);
}
