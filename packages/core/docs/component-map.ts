// Component maps: Markdown docs that hold a component table and an edge table.
// This is the one reader of those tables. The web map view and
// scripts/component-map.mjs both use it, so it has no imports and only syntax
// that Node can strip.
//
// Format. Search indexes match these words literally, so a doc that differs fails:
//   Mã bản đồ: `project/region`                           the map id
//   | Mã | Tên | Vấn đề | Trạng thái | Bước | Link |      components
//   | Từ | Đến | Nhãn | Tình trạng |                      edges
// The English words in WORDS work too. An id is `project/slug` in backticks.

export const MAX_PROBLEM_CHARS = 60;

export const WORDS = {
  components: ["Mã | Tên | Vấn đề | Trạng thái | Bước | Link", "Id | Name | Problem | Status | Step | Links"],
  edges: ["Từ | Đến | Nhãn | Tình trạng", "From | To | Label | State"],
};
export const STATUS_WORDS = {
  done: ["done", "xong"],
  partial: ["partial", "một phần"],
  open: ["open", "chưa"],
  unknown: ["unknown", "chưa rõ"],
};
export const EDGE_WORDS = {
  works: ["works", "có"],
  missing: ["missing", "chưa có"],
  conflict: ["conflict", "vướng"],
};

export type ComponentStatus = keyof typeof STATUS_WORDS;
export type EdgeState = keyof typeof EDGE_WORDS;
export type MapLayout = "TB" | "LR" | "rows";

export interface MapComponent {
  id: string;
  name: string;
  problem: string;
  status: ComponentStatus;
  step: number | null;
  links: string;
  group: string;
  line: number;
}

export interface MapEdge {
  from: string;
  to: string;
  label: string;
  state: EdgeState;
  line: number;
}

export interface ComponentMapData {
  name: string;
  id: string;
  title: string;
  components: MapComponent[];
  edges: MapEdge[];
  mermaid: { source: string; start: number; end: number } | null;
  layout: MapLayout;
  errors: string[];
}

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

const keyOf = <K extends string>(table: Record<K, string[]>, word: string): K | undefined =>
  (Object.keys(table) as K[]).find((key) => table[key].includes(word.trim().toLowerCase().normalize("NFC")));

function cellsOf(line: string): string[] {
  const inner = line.trim().replace(/^\|/, "").replace(/(?<!\\)\|$/, "");
  return inner.split(/(?<!\\)\|/).map((cell) => cell.replaceAll("\\|", "|").trim());
}

/** Reads one map. Returns null for a doc without a map id. */
export function parseMap(markdown: string, name = "map"): ComponentMapData | null {
  const lines = markdown.replaceAll("\r\n", "\n").split("\n");
  const map: Omit<ComponentMapData, "id"> & { id: string | null } = {
    name, id: null, title: "", components: [], edges: [], mermaid: null, layout: "TB", errors: [],
  };
  const fail = (index: number, message: string) => map.errors.push(`${name}:${index + 1}: ${message}`);
  let heading = "";

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]!;
    const fence = line.match(FENCE);
    if (fence) {
      const start = i;
      const mark = fence[1]!;
      // The closing fence may be longer than the opening one.
      const close = new RegExp(`^ {0,3}${mark}${mark[0]}*\\s*$`);
      while (++i < lines.length && !close.test(lines[i]!));
      if (i === lines.length) fail(start, "this code block is never closed");
      if (fence[2] === "mermaid" && !map.mermaid) {
        const source = lines.slice(start + 1, i).join("\n");
        map.mermaid = { source, start: start + 1, end: i };
        map.layout = (source.match(LAYOUT)?.[1] as MapLayout | undefined) ?? "TB";
        const stray = lines.slice(start + 1, i).findIndex((text) => MARKDOWN.test(text));
        if (stray >= 0) fail(start + 1 + stray, "the Mermaid block holds Markdown; close its fence above this line");
      }
      continue;
    }
    const title = line.match(/^#{1,6}\s+(.+)$/);
    if (title) heading = title[1]!.trim();
    map.id ??= line.match(MAP_ID)?.[1] ?? null;

    if (!TABLE_ROW.test(line)) continue;
    if (!line.trim().startsWith("|") || !/^\s*\|[\s|:-]+$/.test(lines[i + 1] ?? "")) {
      fail(i, "this table row is outside a table; look for a blank line above it or a missing separator line");
      continue;
    }
    const header = cellsOf(line).join(" | ").normalize("NFC");
    const rows: [number, string[]][] = [];
    for (i += 2; i < lines.length && lines[i]!.trim().startsWith("|"); i++) rows.push([i, cellsOf(lines[i]!)]);
    i--;
    const isEdges = WORDS.edges.includes(header);
    if (!isEdges && !WORDS.components.includes(header)) {
      // A table with ids and other column names is a mistyped map table, not prose.
      if (rows.some(([, cells]) => ID.test(cells[0]!))) fail(rows[0]![0] - 2, `unknown columns "${header}"`);
      continue;
    }
    const width = isEdges ? 4 : 6;
    for (const [at, cells] of rows) {
      if (cells.length !== width) { fail(at, `expected ${width} cells, found ${cells.length}`); continue; }
      const id = cells[0]!.match(ID)?.[1];
      if (!id) { fail(at, `bad id ${cells[0] || "(empty)"}`); continue; }
      if (isEdges) {
        const [, toCell, label, stateWord] = cells as [string, string, string, string];
        const to = toCell.match(ID)?.[1];
        const state = keyOf(EDGE_WORDS, stateWord);
        if (!to) fail(at, `bad id ${toCell || "(empty)"}`);
        if (!label) fail(at, "an edge needs a label");
        // Mermaid prints escaped characters of an edge label as they are.
        if (/["<>&#|`]/.test(label)) fail(at, `the label "${label}" has a character Mermaid cannot draw`);
        if (!state) fail(at, `unknown edge state "${stateWord}"`);
        if (to && state) map.edges.push({ from: id, to, label, state, line: at + 1 });
        continue;
      }
      const [, label, problem, statusWord, step, links] = cells as [string, string, string, string, string, string];
      const status = keyOf(STATUS_WORDS, statusWord);
      if (!label) fail(at, `${id} has no name`);
      if (!problem) fail(at, `${id} has no problem`);
      if ([...problem].length > MAX_PROBLEM_CHARS) fail(at, `the problem of ${id} is longer than ${MAX_PROBLEM_CHARS} characters`);
      if (!status) fail(at, `unknown status "${statusWord}"`);
      if (!/^(-|\d+)$/.test(step)) fail(at, `step of ${id} must be a number or "-"`);
      map.components.push({ id, name: label, problem, status: status ?? "unknown", step: step === "-" ? null : Number(step), links, group: heading, line: at + 1 });
    }
  }
  return map.id === null ? null : (map as ComponentMapData);
}

export interface MapLink {
  id: string;
  label: string;
}

export interface MapLinks {
  issues: MapLink[];
  docs: MapLink[];
  web: { url: string; label: string }[];
}

// A label may hold escaped brackets, a URL one level of parentheses.
const LINK = /\[((?:\\.|[^\]\\])*)\]\(\s*((?:[^()\s]|\([^()\s]*\))+)\s*\)/g;
const MENTION = /^mention:\/\/(issue|doc)\/([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$/i;

/** The links in a table cell. Only mentions and http links count. */
export function linksOf(cell: string): MapLinks {
  const links: MapLinks = { issues: [], docs: [], web: [] };
  for (const [, raw, url] of cell.matchAll(LINK)) {
    const label = raw!.replace(/\\(.)/g, "$1");
    const mention = url!.match(MENTION);
    if (mention) links[mention[1]!.toLowerCase() === "issue" ? "issues" : "docs"].push({ id: mention[2]!, label });
    else if (/^https?:\/\//i.test(url!)) links.web.push({ url: url!, label });
  }
  return links;
}
