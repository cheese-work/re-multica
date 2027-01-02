#!/usr/bin/env node
// Validates the fork ledger (FORK-FEATURES.md plus one file per newer change in
// fork-features/): every fork change has a status, an Architecture C verdict and
// the four retirement fields, and no unit is counted twice. Prints the public
// count, which is computed so that no entry has to edit a shared total.
// Usage: node scripts/check-fork-features.mjs [path] [--base <ref>] [--upstream <ref>] [--pr-event <path>]
// With --base, an entry changed since that ref may not stay "planned" when the
// commit that added it already shipped code. With --upstream too, a new
// production folder that upstream does not have needs an entry naming it.
// Each entry file added or changed, beyond its Status and PR lines, must also
// say what upstream already has:
//   - **Upstream checked:** <upstream main sha> <YYYY-MM-DD>; nearest: <link | none (searched: terms)>; lacks: <text>
import { execFileSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

const STATUSES = new Set(["planned", "delivered", "retired"]);
const FIELDS = ["Gap", "Reproduce", "Retire when", "Rollback"];
const PRODUCTION = /^(server|apps|packages)\/.*\.(go|ts|tsx|js|mjs|sh|sql)$/;
const PR_ENTRY = /^fork-features\/([a-z0-9]+(?:-[a-z0-9]+)*)\.md$/;
const FEATURE_TITLE = /^(?:\[(?:squash|merge)\]\s+)?feat(?:\([^)]+\))?!?:/;
const TEST_FILE = /(_test\.go|\.(test|spec)\.[a-z]+)$/;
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
  return `${verdicts.filter((v) => v === "public").length} public / ${units} classified`;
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

const gitIn = (ledgerPath, ...args) =>
  execFileSync("git", ["-C", dirname(ledgerPath), ...args], { encoding: "utf8", maxBuffer: 64 << 20 });
const gitLines = (ledgerPath, ...args) => gitIn(ledgerPath, ...args).split("\n").filter(Boolean);
const entryPath = (name) => `fork-features/${name}.md`;
// Where the branch left the base: what the base gained since is not its change.
const forkPoint = (ledgerPath, base) => gitLines(ledgerPath, "merge-base", base, "HEAD")[0];
// The base copy of a file, or "" when the base does not have it.
const atBase = (ledgerPath, base, path) =>
  gitLines(ledgerPath, "ls-tree", "--name-only", base, "--", path).length ? gitIn(ledgerPath, "show", `${base}:./${path}`) : "";

// The base tree is authoritative even when the new entry adds its own titles.
export function forkTitleMatches(ledgerPath, base, entries) {
  const files = gitLines(ledgerPath, "ls-tree", "-r", "--name-only", base, "--", "packages/views/locales/en")
    .filter((path) => /^packages\/views\/locales\/en\/[^/]+[.]json$/.test(path));
  const titles = new Map();
  function collect(tree, file, prefix = "") {
    for (const [key, value] of Object.entries(tree)) {
      const path = prefix ? `${prefix}.${key}` : key;
      if (typeof value === "string" && /(?:^|_)title$/i.test(key)) {
        const title = unitKey(value);
        if (title && !titles.has(title)) titles.set(title, { title: value, file, key: path });
      } else if (value && typeof value === "object" && !Array.isArray(value)) {
        collect(value, file, path);
      }
    }
  }
  for (const file of files) collect(JSON.parse(gitIn(ledgerPath, "show", `${base}:./${file}`)), file);
  return entries.flatMap(({ name, body }) => {
    const search = field(body, "Upstream checked").match(/; nearest: none \(searched: ([^)]+)\); lacks:/)?.[1];
    if (!search) return [];
    return [...new Set(search.split(",").map(unitKey).filter(Boolean))].flatMap((term) =>
      [...titles].filter(([title]) => title === term || (term.includes(" ") && ` ${title} `.includes(` ${term} `)))
        .map(([, title]) => ({ entry: name, term, ...title })),
    );
  });
}

// needsUpstreamCheck drops the entries whose only change is their Status or PR:
// recording a merge is not new work.
export function needsUpstreamCheck(ledgerPath, base) {
  const work = (text) => text.replace(/^- \*\*(Status|PR):\*\*.*$/gm, "");
  const from = forkPoint(ledgerPath, base);
  return new Set(
    [...touchedEntries(ledgerPath, base)].filter(
      (name) => work(atBase(ledgerPath, from, entryPath(name))) !== work(readFileSync(join(dirname(ledgerPath), entryPath(name)), "utf8")),
    ),
  );
}

// The row and section of one ledger ID, to see whether a change touched it.
const rowText = (text, id) =>
  (text.split("\n").find((l) => l.startsWith(`| ${id} |`)) ?? "") + (text.split(`\n### ${id} · `)[1]?.split(/\n#{2,3} /)[0].trim() ?? "");

// A feature may extend an existing ledger unit without changing its description.
function missingFeatureCoverage(ledgerPath, base, text, entries, { title, body }) {
  if (!FEATURE_TITLE.test(title)) return [];
  const changed = gitIn(ledgerPath, "diff", "--no-renames", "--name-only", "--relative", "-z", `${base}...HEAD`, "--").split("\0");
  const hasProductChange = changed.some((path) =>
    (PRODUCTION.test(path) || /^(?:apps|packages)\/.*\.(?:jsx|css)$/.test(path)) && !path.startsWith("apps/docs/") && !TEST_FILE.test(path) &&
    !/\/(?:__tests__|__mocks__|tests?|testdata|fixtures|mocks)\//.test(path),
  );
  if (!hasProductChange) return [];

  const fileIds = new Set(entries.map(({ name }) => name));
  if (changed.some((path) => fileIds.has(path.match(PR_ENTRY)?.[1]))) return [];

  const rowIds = (tableAfter(text, "Ledger")?.rows ?? []).map(([id]) => id);
  if (changed.includes("FORK-FEATURES.md")) {
    const before = atBase(ledgerPath, forkPoint(ledgerPath, base), "FORK-FEATURES.md");
    if (rowIds.some((id) => rowText(before, id) !== rowText(text, id))) return [];
  }

  const ids = new Set([...fileIds, ...rowIds]);
  const description = (body ?? "").replace(/<!--[\s\S]*?-->/g, "");
  const references = description.matchAll(/^Fork-Feature:[ \t]+(?:`([\w-]+)`|([\w-]+))[ \t]*\r?$/gm);
  if ([...references].some(([, quoted, plain]) => ids.has(quoted ?? plain))) {
    if (isChecked(description.match(/^Upstream checked:[ \t]+(.*)$/m)?.[1]?.trim() ?? "")) return [];
    return ["Add this standalone PR description line: Upstream checked: <40-char upstream sha> <YYYY-MM-DD>; nearest: <link | none (searched: terms)>; lacks: <text>"];
  }

  return ["This product feature needs a fork ledger entry. Add or update an entry under fork-features/, or put Fork-Feature: <entry-id> on its own line in the PR description."];
}

// shipped says whether the oldest commit in the log also changed something
// other than documents and this check.
function shipped(ledgerPath, ...logArgs) {
  const commit = gitLines(ledgerPath, "log", "--format=%H", ...logArgs).at(-1);
  return Boolean(commit) && gitLines(ledgerPath, "show", "--name-only", "--format=", commit).some(
    (f) => !/\.mdx?$/.test(f) && !f.startsWith("scripts/check-fork-features") && f !== "package.json",
  );
}

// mergedButPlanned names the touched entries that still say "planned" although
// the commit that added them on the base already carried their code.
export function mergedButPlanned(ledgerPath, base) {
  const text = readFileSync(ledgerPath, "utf8");
  const from = forkPoint(ledgerPath, base);
  const before = atBase(ledgerPath, from, "FORK-FEATURES.md");
  const changed = touchedEntries(ledgerPath, base);
  const files = readEntries(ledgerPath)
    .filter((e) => changed.has(e.name) && field(e.body, "Status") === "planned")
    .filter((e) => shipped(ledgerPath, "--diff-filter=A", from, "--", entryPath(e.name)))
    .map((e) => e.name);
  const rows = (tableAfter(text, "Ledger")?.rows ?? [])
    .filter(([id, , status]) => status === "planned" && rowText(before, id) && rowText(before, id) !== rowText(text, id))
    .filter(([id]) => shipped(ledgerPath, `-S### ${id} · `, from, "--", "FORK-FEATURES.md"))
    .map(([id]) => id);
  return [...rows, ...files].map((id) => `${id}: its code is merged, so set Status to delivered (or retired) and cite the PR`);
}

// unrecordedFolders names new production folders that upstream does not have
// and no ledger text mentions. A recorded folder covers the folders inside it.
export function unrecordedFolders(ledgerPath, base, upstream) {
  const from = forkPoint(ledgerPath, base);
  const has = (ref, dir) => gitLines(ledgerPath, "ls-tree", "-d", "--name-only", ref, "--", dir).length > 0;
  const added = gitLines(ledgerPath, "diff", "--name-only", "--relative", "--diff-filter=AR", `${base}...HEAD`)
    .filter((f) => PRODUCTION.test(f) && !TEST_FILE.test(f));
  const folders = [...new Set(added.map((f) => dirname(f)))].filter((d) => !has(from, d) && !has(upstream, d)).sort();
  const ledger = [readFileSync(ledgerPath, "utf8"), ...readEntries(ledgerPath).map((e) => e.body)].join("\n");
  const mentions = (dir, end) => new RegExp(`${dir.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}${end}`).test(ledger);
  const named = (dir) => mentions(dir, "(?![\\w-])");
  // A fork-only parent counts only when named itself, not through another child.
  const inRecorded = (dir) => {
    for (let parent = dirname(dir); parent !== "."; parent = dirname(parent)) {
      if (!has(upstream, parent) && mentions(parent, "(?!/?[\\w-])")) return true;
    }
    return false;
  };
  const missing = [];
  for (const dir of folders) {
    if (!named(dir) && !inRecorded(dir) && !folders.some((d) => dir.startsWith(`${d}/`) && (named(d) || missing.includes(d)))) missing.push(dir);
  }
  return missing.map((dir) => `${dir}: new fork-only folder; add fork-features/<name>.md that names it`);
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
  const { values, positionals } = parseArgs({
    options: { base: { type: "string" }, upstream: { type: "string" }, "pr-event": { type: "string" }, "pr-env": { type: "boolean" } },
    allowPositionals: true,
  });
  if ((values["pr-event"] || values["pr-env"]) && !values.base) {
    console.error("--pr-event and --pr-env require --base");
    process.exit(1);
  }
  const path = positionals[0] ?? fileURLToPath(new URL("../FORK-FEATURES.md", import.meta.url));
  let text;
  try {
    text = readFileSync(path, "utf8");
  } catch {
    console.error(`${path}: not found`);
    process.exit(1);
  }
  const entries = readEntries(path);
  const eventPath = values["pr-event"];
  const errors = checkLedger(text, entries, values.base && !eventPath ? needsUpstreamCheck(path, values.base) : undefined);
  if (eventPath) {
    const { pull_request: pr } = JSON.parse(readFileSync(eventPath, "utf8"));
    errors.push(...missingFeatureCoverage(path, values.base, text, entries, pr));
  } else if (values.base) {
    if (values["pr-env"]) {
      errors.push(...missingFeatureCoverage(path, values.base, text, entries, { title: process.env.PR_TITLE ?? "", body: process.env.PR_BODY }));
    }
    errors.push(...mergedButPlanned(path, values.base));
    if (values.upstream) errors.push(...unrecordedFolders(path, values.base, values.upstream));
  }
  for (const e of errors) console.error(e);
  if (errors.length) process.exit(1);
  if (values.base) {
    const from = forkPoint(path, values.base);
    const touched = touchedEntries(path, values.base);
    const added = entries.filter(({ name }) => touched.has(name) && !atBase(path, from, entryPath(name)));
    if (added.length > 0) {
      try {
        for (const match of forkTitleMatches(path, values.base, added)) {
          console.log(`Existing UI (report only): ${match.entry} · "${match.term}" → "${match.title}" (${match.file}:${match.key})`);
        }
      } catch (error) {
        console.warn(`Existing UI report unavailable: ${error.message.split("\n")[0]}`);
      }
    }
  }
  console.log(`${path}: ok, feature rows ${featureShare(text, entries)}`);
}
