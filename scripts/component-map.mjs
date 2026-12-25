#!/usr/bin/env node
// Component maps: Markdown docs that hold a component table and an edge table.
// The tables are the source. The Mermaid block is generated from them.
//
//   node scripts/component-map.mjs check <file.md>...     fail on a bad or drifted map
//   node scripts/component-map.mjs write <file.md>...     redraw the Mermaid blocks
//   node scripts/component-map.mjs check --docs [multica flags]
//   node scripts/component-map.mjs write --docs [multica flags]
//
// Pass every map at once: an edge may point to a component of another map.
// `--docs` reads the maps from the workspace knowledge base through the
// multica CLI; flags after it (such as --profile) go to that CLI.
//
// Format. Search indexes match these words literally, so a doc that differs fails:
//   Mã bản đồ: `project/region`                           the map id
//   | Mã | Tên | Vấn đề | Trạng thái | Bước | Link |      components
//   | Từ | Đến | Nhãn | Tình trạng |                      edges
// The English words in WORDS work too. An id is `project/slug` in backticks.
// Component tables under different headings become groups in the diagram. An
// edge to another map stays in the table and is not drawn.
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

export const MAX_BOXES = 12;
export const MAX_PROBLEM_CHARS = 60;
// Characters per line in a box. Rows are wide, so their boxes are narrow.
const WRAP = { TB: 22, LR: 28, rows: 17 };

const WORDS = {
  components: ["Mã | Tên | Vấn đề | Trạng thái | Bước | Link", "Id | Name | Problem | Status | Step | Links"],
  edges: ["Từ | Đến | Nhãn | Tình trạng", "From | To | Label | State"],
};

const STATUS = {
  done: { words: ["done", "xong"], mark: "●", style: "stroke:#16a34a,fill:#22c55e1f" },
  partial: { words: ["partial", "một phần"], mark: "◐", style: "stroke:#d97706,fill:#f59e0b1f" },
  open: { words: ["open", "chưa"], mark: "○", style: "stroke:#dc2626,fill:#ef44441f" },
  unknown: { words: ["unknown", "chưa rõ"], mark: "?", style: "stroke:#6b7280,fill:#6b72801f,stroke-dasharray:4 3" },
};
const EDGE = {
  works: { words: ["works", "có"], arrow: "-->" },
  missing: { words: ["missing", "chưa có"], arrow: "-.->" },
  conflict: { words: ["conflict", "vướng"], arrow: "<-.->" },
};
const ID = /^`([a-z0-9-]+\/[a-z0-9-]+)`$/;
const MAP_ID = /^(?:Mã bản đồ|Map id): `([a-z0-9-]+(?:\/[a-z0-9-]+)?)`\s*$/;
// CommonMark: up to three spaces, three or more marks, then the info string.
const FENCE = /^ {0,3}(`{3,}(?=[^`]*$)|~{3,})\s*([\w-]*)/;
// Mermaid has no such lines: a block with one ran past its end into the page.
const MARKDOWN = /^\s*(?:\||#{1,6}\s|`{3}|~{3})/;
// A line that only makes sense inside a table. The first bar is optional in Markdown.
const TABLE_ROW = /^\s*(?:\||`[a-z0-9-]+\/[a-z0-9-]+`\s*\|)/;
// Set by hand in the Mermaid block and kept when it is redrawn.
const LAYOUT = /^%% layout: (TB|LR|rows)$/m;

const keyOf = (table, word) =>
  Object.keys(table).find((key) => table[key].words.includes(word.trim().toLowerCase().normalize("NFC")));

function cellsOf(line) {
  const inner = line.trim().replace(/^\|/, "").replace(/(?<!\\)\|$/, "");
  return inner.split(/(?<!\\)\|/).map((cell) => cell.replaceAll("\\|", "|").trim());
}

/** Reads one map. Returns null for a doc without a map id. */
export function parseMap(markdown, name = "map") {
  const lines = markdown.replaceAll("\r\n", "\n").split("\n");
  const map = { name, id: null, title: "", components: [], edges: [], mermaid: null, layout: "TB", errors: [] };
  const fail = (index, message) => map.errors.push(`${name}:${index + 1}: ${message}`);
  let heading = "";

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const fence = line.match(FENCE);
    if (fence) {
      const start = i;
      // The closing fence may be longer than the opening one.
      const close = new RegExp(`^ {0,3}${fence[1]}${fence[1][0]}*\\s*$`);
      while (++i < lines.length && !close.test(lines[i]));
      if (i === lines.length) fail(start, "this code block is never closed");
      if (fence[2] === "mermaid" && !map.mermaid) {
        const source = lines.slice(start + 1, i).join("\n");
        map.mermaid = { source, start: start + 1, end: i };
        map.layout = source.match(LAYOUT)?.[1] ?? "TB";
        const stray = lines.slice(start + 1, i).findIndex((text) => MARKDOWN.test(text));
        if (stray >= 0) fail(start + 1 + stray, "the Mermaid block holds Markdown; close its fence above this line");
      }
      continue;
    }
    const title = line.match(/^#{1,6}\s+(.+)$/);
    if (title) heading = title[1].trim();
    map.id ??= line.match(MAP_ID)?.[1] ?? null;

    if (!TABLE_ROW.test(line)) continue;
    if (!line.trim().startsWith("|") || !/^\s*\|[\s|:-]+$/.test(lines[i + 1] ?? "")) {
      fail(i, "this table row is outside a table; look for a blank line above it or a missing separator line");
      continue;
    }
    const header = cellsOf(line).join(" | ").normalize("NFC");
    const rows = [];
    for (i += 2; i < lines.length && lines[i].trim().startsWith("|"); i++) rows.push([i, cellsOf(lines[i])]);
    i--;
    const isEdges = WORDS.edges.includes(header);
    if (!isEdges && !WORDS.components.includes(header)) {
      // A table with ids and other column names is a mistyped map table, not prose.
      if (rows.some(([, cells]) => ID.test(cells[0]))) fail(rows[0][0] - 2, `unknown columns "${header}"`);
      continue;
    }
    const width = isEdges ? 4 : 6;
    for (const [at, cells] of rows) {
      if (cells.length !== width) { fail(at, `expected ${width} cells, found ${cells.length}`); continue; }
      const id = cells[0].match(ID)?.[1];
      if (!id) { fail(at, `bad id ${cells[0] || "(empty)"}`); continue; }
      if (isEdges) {
        const to = cells[1].match(ID)?.[1];
        const state = keyOf(EDGE, cells[3]);
        if (!to) fail(at, `bad id ${cells[1] || "(empty)"}`);
        if (!cells[2]) fail(at, "an edge needs a label");
        // Mermaid prints escaped characters of an edge label as they are.
        if (/["<>&#|`]/.test(cells[2])) fail(at, `the label "${cells[2]}" has a character Mermaid cannot draw`);
        if (!state) fail(at, `unknown edge state "${cells[3]}"`);
        if (to && state) map.edges.push({ from: id, to, label: cells[2], state, line: at + 1 });
        continue;
      }
      const [, label, problem, statusWord, step, links] = cells;
      const status = keyOf(STATUS, statusWord);
      if (!label) fail(at, `${id} has no name`);
      if (!problem) fail(at, `${id} has no problem`);
      if ([...problem].length > MAX_PROBLEM_CHARS) fail(at, `the problem of ${id} is longer than ${MAX_PROBLEM_CHARS} characters`);
      if (!status) fail(at, `unknown status "${statusWord}"`);
      if (!/^(-|\d+)$/.test(step)) fail(at, `step of ${id} must be a number or "-"`);
      map.components.push({ id, name: label, problem, status: status ?? "unknown", step: step === "-" ? null : Number(step), links, group: heading, line: at + 1 });
    }
  }
  return map.id ? map : null;
}

// Characters with a meaning in a quoted Mermaid label.
const text = (value) =>
  value.replaceAll("`", "").replace(/\[([^\]]*)\]\([^)]*\)/g, "$1").replace(/[#&"<>|]/g, (c) => `#${c.codePointAt(0)};`);

function wrap(value, width) {
  const out = [""];
  for (const word of value.split(/\s+/)) {
    const next = `${out.at(-1)} ${word}`.trim();
    if ([...next].length > width && out.at(-1)) out.push(word);
    else out[out.length - 1] = next;
  }
  return out.map(text).join("<br/>");
}

/** The Mermaid source for one map. Same tables in, same text out. */
export function drawMap(map) {
  const node = new Map(map.components.map((component, index) => [component.id, `c${index + 1}`]));
  const box = (c) => `${node.get(c.id)}["${STATUS[c.status].mark} ${text(c.name)}<br/>${wrap(c.problem, WRAP[map.layout])}"]:::${c.status}`;
  const arrow = (from, to, label, state) => `${from} ${EDGE[state].arrow}|"${label}"| ${to}`;
  const groups = [...new Set(map.components.map((c) => c.group))];
  const groupOf = new Map(map.components.map((c) => [c.id, groups.indexOf(c.group)]));
  const drawn = map.edges.filter((edge) => node.has(edge.from) && node.has(edge.to));
  const rows = map.layout === "rows" && groups.length > 1;
  const out = [
    '%%{init: {"flowchart": {"nodeSpacing": 24, "rankSpacing": 26, "padding": 8, "diagramPadding": 4, "wrappingWidth": 320}}}%%',
    "%% Generated from the tables below by scripts/component-map.mjs. Edit the tables.",
    `%% layout: ${map.layout}`,
    `flowchart ${map.layout === "LR" ? "LR" : "TB"}`,
  ];

  const between = new Map();
  for (const edge of rows ? drawn : []) {
    const [a, b] = [groupOf.get(edge.from), groupOf.get(edge.to)];
    if (a === b) continue;
    const key = `${Math.min(a, b)} ${Math.max(a, b)}`;
    between.set(key, [...(between.get(key) ?? []), { ...edge, down: a < b }]);
  }
  // One line per pair of rows: two opposite lines would make Mermaid flip the rows.
  for (const [key, edges] of between) {
    const [a, b] = key.split(" ").map((n) => `g${Number(n) + 1}`);
    const [down, up] = [edges.some((e) => e.down), edges.some((e) => !e.down)];
    const label = edges.map((e) => `${down && up ? (e.down ? "↓ " : "↑ ") : ""}${text(e.label)}`).join("<br/>");
    const arrow = down && up ? "<-->" : EDGE[edges[0].state].arrow;
    out.push(`  ${down ? a : b} ${arrow}|"${label}"| ${down ? b : a}`);
  }

  // Mermaid lays out the last subgraph first, and the first row must win when the road loops back.
  const order = [...groups.entries()];
  for (const [index, group] of rows ? order.reverse() : order) {
    const members = map.components.filter((c) => c.group === group);
    if (groups.length > 1) out.push(`  subgraph g${index + 1}["${text(group)}"]`);
    // Rows run back and forth, so the end of one is near the start of the next.
    if (rows) out.push(`    direction ${index % 2 ? "RL" : "LR"}`);
    out.push(...members.map((c) => `    ${box(c)}`));
    if (rows) {
      for (const e of drawn.filter((e) => groupOf.get(e.from) === index && groupOf.get(e.to) === index)) {
        out.push(`    ${arrow(node.get(e.from), node.get(e.to), text(e.label), e.state)}`);
      }
    }
    if (groups.length > 1) out.push("  end");
  }
  if (!rows) out.push(...drawn.map((e) => `  ${arrow(node.get(e.from), node.get(e.to), text(e.label), e.state)}`));
  for (const status of Object.keys(STATUS)) {
    if (map.components.some((c) => c.status === status)) out.push(`  classDef ${status} ${STATUS[status].style}`);
  }
  return out.join("\n");
}

/** Every problem in a set of maps, as readable lines. */
export function checkMaps(maps) {
  const errors = maps.flatMap((map) => map.errors);
  const owner = new Map();
  const mapIds = new Map();
  for (const map of maps) {
    if (mapIds.has(map.id)) errors.push(`${map.name}: map id ${map.id} is also used by ${mapIds.get(map.id)}`);
    else mapIds.set(map.id, map.name);
    if (!map.components.length) errors.push(`${map.name}: no component table`);
    if (map.components.length > MAX_BOXES) errors.push(`${map.name}: ${map.components.length} components, at most ${MAX_BOXES}; split the map`);
    for (const c of map.components) {
      if (owner.has(c.id)) errors.push(`${map.name}:${c.line}: duplicate id ${c.id}, first used in ${owner.get(c.id)}`);
      else owner.set(c.id, `${map.name}:${c.line}`);
      if (c.id.split("/")[0] !== map.id.split("/")[0]) errors.push(`${map.name}:${c.line}: ${c.id} does not start with ${map.id.split("/")[0]}/`);
    }
  }
  const seen = new Set();
  for (const map of maps) {
    const own = new Set(map.components.map((c) => c.id));
    for (const e of map.edges) {
      for (const end of [e.from, e.to]) if (!owner.has(end)) errors.push(`${map.name}:${e.line}: edge to missing component ${end}`);
      if (!own.has(e.from)) errors.push(`${map.name}:${e.line}: write this edge in the map that holds ${e.from}`);
      const key = `${e.from} ${e.to}`;
      if (seen.has(key)) errors.push(`${map.name}:${e.line}: second edge from ${e.from} to ${e.to}; put both labels in one row`);
      seen.add(key);
    }
    if (!map.mermaid) errors.push(`${map.name}: no Mermaid block`);
    else if (map.mermaid.source.trim() !== drawMap(map)) errors.push(`${map.name}: the diagram differs from its tables; run the write command`);
  }
  return errors;
}

/**
 * The doc with its Mermaid block redrawn. The block must exist, even empty.
 * A map that did not parse in full comes back unchanged: the diagram would lose
 * boxes, and a block with a wrong end would take the tables with it.
 */
export function redraw(markdown, map) {
  if (!map.mermaid || map.errors.length || !map.components.length) return markdown;
  const lines = markdown.replaceAll("\r\n", "\n").split("\n");
  lines.splice(map.mermaid.start, map.mermaid.end - map.mermaid.start, drawMap(map));
  return lines.join("\n");
}

function main([command, ...args]) {
  if (!["check", "write"].includes(command) || !args.length) {
    console.error("usage: component-map.mjs check|write <file.md>... | --docs [multica flags]");
    return 2;
  }
  const fromDocs = args[0] === "--docs";
  const flags = args.slice(1);
  const cli = (...rest) => JSON.parse(execFileSync("multica", [...rest, ...flags, "--output", "json"], { encoding: "utf8", maxBuffer: 1 << 26, stdio: "pipe" }));
  const sources = fromDocs
    ? cli("doc", "list", "--scope", "workspace").docs.map(({ id }) => cli("doc", "get", id)).map((doc) => ({ name: doc.title, body: doc.content, doc }))
    : args.map((file) => ({ name: file, body: readFileSync(file, "utf8"), file }));
  const read = () => sources.map((source) => ({ source, map: parseMap(source.body, source.name) })).filter(({ map }) => map);

  const save = (source, next) => {
    if (source.file) return writeFileSync(source.file, next);
    const { id, revision } = source.doc;
    const dir = mkdtempSync(join(tmpdir(), "component-map-"));
    try {
      writeFileSync(join(dir, "doc.md"), next);
      cli("doc", "update", id, "--base-revision", String(revision), "--content-file", join(dir, "doc.md"), "--message", "Redraw the component map from its tables");
    } finally {
      rmSync(dir, { recursive: true });
    }
  };

  const failed = [];
  if (command === "write") {
    for (const { source, map } of read()) {
      const next = redraw(source.body, map);
      if (next === source.body) continue;
      try {
        save(source, next);
        // The server merges an edit made since the read, so check what it saved.
        source.body = source.file ? next : cli("doc", "get", source.doc.id).content;
        console.log(`redrew ${source.name}`);
      } catch (error) {
        // One refused map must not keep the others stale.
        failed.push(`${source.name}: write failed: ${(error.stderr || error.message).trim()}`);
      }
    }
  }
  const maps = read().map(({ map }) => map);
  const errors = [...failed, ...(maps.length ? checkMaps(maps) : ["no component map found"])];
  for (const error of errors) console.error(error);
  console.log(`${maps.length} maps, ${maps.flatMap((m) => m.components).length} components, ${maps.flatMap((m) => m.edges).length} edges, ${errors.length} problems`);
  return errors.length ? 1 : 0;
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) process.exitCode = main(process.argv.slice(2));
