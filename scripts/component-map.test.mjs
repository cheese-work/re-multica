import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { checkMaps, drawMap, MAX_BOXES, parseMap, redraw } from "./component-map.mjs";

// Sample data only: a made-up shop.
const row = (id, over = {}) => {
  const c = { name: id, problem: "Does its job", status: "xong", step: "-", links: "-", ...over };
  return `| \`shop/${id}\` | ${c.name} | ${c.problem} | ${c.status} | ${c.step} | ${c.links} |`;
};
const edge = (from, to, label = "order", state = "có") => `| \`${from}\` | \`${to}\` | ${label} | ${state} |`;
function doc({ id = "shop", rows = [row("cart"), row("stock")], edges = [edge("shop/cart", "shop/stock")], layout = "TB", header } = {}) {
  return [
    `Mã bản đồ: \`${id}\``, "", "A made-up shop.", "", "```mermaid", `%% layout: ${layout}`, "```", "",
    "## Thành phần", "", header ?? "| Mã | Tên | Vấn đề | Trạng thái | Bước | Link |", "| --- | --- | --- | --- | --- | --- |", ...rows, "",
    "## Quan hệ", "", "| Từ | Đến | Nhãn | Tình trạng |", "| --- | --- | --- | --- |", ...edges, "",
  ].join("\n");
}
const drawn = (options) => { const body = doc(options); return redraw(body, parseMap(body)); };
const problems = (...bodies) => checkMaps(bodies.map((body, i) => parseMap(body, `map${i + 1}`)));

test("a drawn map is clean, and drawing it again changes nothing", () => {
  const body = drawn();
  assert.deepEqual(problems(body), []);
  assert.equal(redraw(body, parseMap(body)), body);
});

test("a changed table makes the diagram stale until it is redrawn", () => {
  const body = drawn().replace("| Does its job | xong |", "| Loses items | một phần |");
  assert.match(problems(body)[0], /the diagram differs from its tables/);
  const fixed = redraw(body, parseMap(body));
  assert.deepEqual(problems(fixed), []);
  assert.match(fixed, /◐ cart<br\/>Loses items"\]:::partial/);
});

test("padding from the web editor does not make a map stale", () => {
  const body = drawn().replace("| `shop/cart` | cart |", "|   `shop/cart`   |  cart     |");
  assert.deepEqual(problems(body), []);
});

test("ids are unique in all maps and edges end at a real component", () => {
  assert.match(problems(drawn({ rows: [row("cart"), row("cart")], edges: [] }))[0], /duplicate id shop\/cart/);
  assert.match(problems(drawn({ edges: [edge("shop/cart", "shop/ghost")] }))[0], /edge to missing component shop\/ghost/);
  const other = drawn({ id: "bank", rows: [row("pay").replace("shop/", "bank/")], edges: [] });
  assert.deepEqual(problems(drawn({ edges: [edge("shop/cart", "bank/pay")] }), other), []);
  assert.match(problems(drawn(), drawn({ id: "shop/two" })).join("\n"), /duplicate id shop\/cart, first used in map1/);
});

test("an edge is written once, in the map that holds its start", () => {
  const other = drawn({ id: "bank", rows: [row("pay").replace("shop/", "bank/")], edges: [edge("shop/cart", "bank/pay")] });
  assert.match(problems(drawn(), other)[0], /write this edge in the map that holds shop\/cart/);
  assert.match(problems(drawn({ edges: [edge("shop/cart", "shop/stock"), edge("shop/cart", "shop/stock", "refund")] }))[0], /second edge/);
});

test("bad rows are reported with their line", () => {
  const bad = [
    [row("cart", { status: "gần xong" }), /map1:\d+: unknown status "gần xong"/],
    [row("cart", { problem: "x".repeat(61) }), /longer than 60/],
    [row("cart", { step: "two" }), /must be a number/],
    [row("cart", { name: "" }), /has no name/],
    ["| cart | Cart | x | xong | - | - |", /bad id cart/],
    ["| `shop/cart` | Cart | x | xong |", /expected 6 cells, found 4/],
  ];
  for (const [line, message] of bad) assert.match(problems(drawn({ rows: [line], edges: [] }))[0], message);
  assert.match(problems(drawn({ edges: [edge("shop/cart", "shop/stock", "a <b>")] }))[0], /Mermaid cannot draw/);
  assert.match(problems(drawn({ edges: [edge("shop/cart", "shop/stock", "order", "maybe")] }))[0], /unknown edge state/);
  assert.match(problems(drawn({ header: "| Mã | Tên | Lỗi | Trạng thái | Bước | Link |" })).join("\n"), /unknown columns/);
});

test("a map over the box limit must be split", () => {
  const rows = Array.from({ length: MAX_BOXES + 1 }, (_, i) => row(`part-${i}`));
  assert.match(problems(drawn({ rows, edges: [] }))[0], /13 components, at most 12/);
});

test("text cannot break out of its box", () => {
  const map = parseMap(doc({ rows: [row("cart", { name: 'A "b" [x](http://y) \\| <i>', problem: "end\\| ok" })], edges: [] }));
  const source = drawMap(map);
  assert.equal(map.components[0].name, 'A "b" [x](http://y) | <i>');
  assert.match(source, /A #34;b#34; x #124; #60;i#62;<br\/>end#124; ok/);
});

test("rows keep the first group on top and draw one line between two groups", () => {
  const body = doc({ layout: "rows", edges: [edge("shop/cart", "shop/stock"), edge("shop/stock", "shop/cart", "count")] })
    .replace(row("stock"), `\n### Later\n\n| Mã | Tên | Vấn đề | Trạng thái | Bước | Link |\n| --- | --- | --- | --- | --- | --- |\n${row("stock")}`);
  const source = drawMap(parseMap(body));
  assert.match(source, /g1 <-->\|"↓ order<br\/>↑ count"\| g2/);
  assert.ok(source.indexOf("subgraph g2") < source.indexOf("subgraph g1"));
});

test("a doc without a map id is not a map, and tables inside a code block are ignored", () => {
  assert.equal(parseMap("# Notes\n\n| `shop/cart` | b |\n| --- | --- |\n"), null);
  assert.equal(parseMap(`Map id: \`shop\`\n\n\`\`\`\`md\n${doc()}\n\`\`\`\``).components.length, 0);
});

test("the command redraws files, then checks them", () => {
  const dir = mkdtempSync(join(tmpdir(), "component-map-test-"));
  const script = fileURLToPath(new URL("./component-map.mjs", import.meta.url));
  try {
    const file = join(dir, "shop.md");
    writeFileSync(file, doc());
    assert.equal(spawnSync(process.execPath, [script, "check", file]).status, 1);
    assert.match(execFileSync(process.execPath, [script, "write", file], { encoding: "utf8" }), /1 maps, 2 components, 1 edges, 0 problems/);
    assert.equal(spawnSync(process.execPath, [script, "check", file]).status, 0);
    // A table that does not parse must not cost the reader a drawn diagram.
    const broken = readFileSync(file, "utf8").replace("| xong |", "| ? |");
    writeFileSync(file, broken);
    assert.equal(spawnSync(process.execPath, [script, "write", file]).status, 1);
    assert.equal(readFileSync(file, "utf8"), broken);
  } finally {
    rmSync(dir, { recursive: true });
  }
});
