// Where the boxes and arrows of a component map go. No React here.
import type { ComponentMapData, MapComponent, MapEdge } from "@multica/core/docs/component-map";

export const BOX = { width: 200, height: 84 };
const MARGIN = 24;
// Rows: wide enough for an edge label between two boxes.
const COLUMN_GAP = 80;
const ROW_GAP = 44;

export interface Arrow extends Pick<MapEdge, "from" | "to" | "label" | "state"> {
  path: string;
  labelX: number;
  labelY: number;
}

export interface Drawing {
  width: number;
  height: number;
  /** Top left corner of each box. */
  boxes: Map<string, { x: number; y: number }>;
  arrows: Arrow[];
}

/** One box per id: a repeated id is an error, and the first row wins. */
export function uniqueComponents(map: ComponentMapData): MapComponent[] {
  const seen = new Map<string, MapComponent>();
  for (const c of map.components) if (!seen.has(c.id)) seen.set(c.id, c);
  return [...seen.values()];
}

/** Edges with both ends in this map. The others show in the panel only. */
function drawnEdges(map: ComponentMapData, boxes: Drawing["boxes"]) {
  return map.edges.filter((e) => e.from !== e.to && boxes.has(e.from) && boxes.has(e.to));
}

/** Each group is one row. Every second row runs right to left, so the order reads as a snake. */
export function layoutRows(map: ComponentMapData): Drawing {
  const rows = new Map<string, MapComponent[]>();
  for (const c of uniqueComponents(map)) rows.set(c.group, [...(rows.get(c.group) ?? []), c]);
  const columns = Math.max(1, ...[...rows.values()].map((row) => row.length));
  const boxes: Drawing["boxes"] = new Map();
  [...rows.values()].forEach((row, r) =>
    row.forEach((c, i) => {
      const column = r % 2 ? columns - 1 - i : i;
      boxes.set(c.id, { x: MARGIN + column * (BOX.width + COLUMN_GAP), y: MARGIN + r * (BOX.height + ROW_GAP) });
    }),
  );
  const pairs = new Map<string, number>();
  const arrows = drawnEdges(map, boxes).map(({ from, to, label, state }) => {
    const pair = [from, to].sort().join(" ");
    const shift = pairs.get(pair) ?? 0;
    pairs.set(pair, shift + 1);
    return { from, to, label, state, ...route(boxes.get(from)!, boxes.get(to)!, shift * 18) };
  });
  return {
    width: MARGIN * 2 + columns * BOX.width + (columns - 1) * COLUMN_GAP,
    // Room under the last row for an arrow that goes around its neighbours.
    height: MARGIN * 2 + Math.max(1, rows.size) * (BOX.height + ROW_GAP),
    boxes,
    arrows,
  };
}

// ponytail: an arrow that skips a row passes behind the boxes between; route
// around them when a real map needs it.
function route(a: { x: number; y: number }, b: { x: number; y: number }, shift: number) {
  if (a.y === b.y && Math.abs(a.x - b.x) === BOX.width + COLUMN_GAP) {
    const y = a.y + BOX.height / 2 + shift;
    const [x1, x2] = a.x < b.x ? [a.x + BOX.width, b.x] : [a.x, b.x + BOX.width];
    return { path: `M${x1},${y} L${x2},${y}`, labelX: (x1 + x2) / 2, labelY: y - 6 };
  }
  const x1 = a.x + BOX.width / 2 + shift;
  const x2 = b.x + BOX.width / 2 + shift;
  if (a.y === b.y) {
    const y = a.y + BOX.height;
    const low = y + ROW_GAP;
    return { path: `M${x1},${y} C${x1},${low} ${x2},${low} ${x2},${y}`, labelX: (x1 + x2) / 2, labelY: y + ROW_GAP * 0.75 };
  }
  const y1 = b.y > a.y ? a.y + BOX.height : a.y;
  const y2 = b.y > a.y ? b.y : b.y + BOX.height;
  const mid = (y1 + y2) / 2;
  return { path: `M${x1},${y1} C${x1},${mid} ${x2},${mid} ${x2},${y2}`, labelX: (x1 + x2) / 2, labelY: mid + 4 };
}

function curve(points: { x: number; y: number }[]) {
  const [first, ...rest] = points;
  const last = rest.pop() ?? first!;
  const turns = rest.map((p, i) => {
    const next = rest[i + 1];
    const end = next ? { x: (p.x + next.x) / 2, y: (p.y + next.y) / 2 } : last;
    return `Q${p.x},${p.y} ${end.x},${end.y}`;
  });
  return `M${first!.x},${first!.y} ${turns.length ? turns.join(" ") : `L${last.x},${last.y}`}`;
}

/** Layouts `TB` and `LR`. dagre loads only when a map needs it. */
export async function layoutGraph(map: ComponentMapData): Promise<Drawing> {
  // One after the other: both pull in lodash-es, which Vitest cannot link twice at once.
  const { layout } = await import("dagre-d3-es/src/dagre/index.js");
  const { Graph } = await import("dagre-d3-es/src/graphlib/index.js");
  const graph = new Graph({ multigraph: true });
  graph.setGraph({ rankdir: map.layout === "LR" ? "LR" : "TB", nodesep: 24, ranksep: 44, marginx: MARGIN, marginy: MARGIN });
  const components = uniqueComponents(map);
  for (const c of components) graph.setNode(c.id, { ...BOX });
  const edges = drawnEdges(map, new Map(components.map((c) => [c.id, { x: 0, y: 0 }])));
  edges.forEach((e, i) => graph.setEdge(e.from, e.to, { width: e.label.length * 7 + 8, height: 18, labelpos: "c" }, String(i)));
  layout(graph, {});
  const size = graph.graph() as { width?: number; height?: number };
  return {
    width: Number.isFinite(size.width) ? size.width! : MARGIN * 2,
    height: Number.isFinite(size.height) ? size.height! : MARGIN * 2,
    boxes: new Map(
      components.map((c) => {
        const node = graph.node(c.id) as { x: number; y: number };
        return [c.id, { x: node.x - BOX.width / 2, y: node.y - BOX.height / 2 }];
      }),
    ),
    arrows: edges.map(({ from, to, label, state }, i) => {
      const edge = graph.edge(from, to, String(i)) as { points: { x: number; y: number }[]; x: number; y: number };
      return { from, to, label, state, path: curve(edge.points), labelX: edge.x, labelY: edge.y + 4 };
    }),
  };
}

export type ArrowKey = "ArrowUp" | "ArrowDown" | "ArrowLeft" | "ArrowRight";

/** The connected box that an arrow key walks to, if one lies that way. */
export function neighbourInDirection(drawing: Drawing, from: string, key: ArrowKey): string | null {
  const a = drawing.boxes.get(from);
  if (!a) return null;
  let best: { id: string; score: number } | null = null;
  for (const arrow of drawing.arrows) {
    const id = arrow.from === from ? arrow.to : arrow.to === from ? arrow.from : null;
    const b = id && drawing.boxes.get(id);
    if (!id || !b) continue;
    const dx = b.x - a.x;
    const dy = b.y - a.y;
    const along = { ArrowRight: dx, ArrowLeft: -dx, ArrowDown: dy, ArrowUp: -dy }[key];
    if (along <= 0) continue;
    const score = along + 2 * Math.abs(key === "ArrowLeft" || key === "ArrowRight" ? dy : dx);
    if (!best || score < best.score) best = { id, score };
  }
  return best?.id ?? null;
}
