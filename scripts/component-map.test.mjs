import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { chmodSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { checkMaps, drawMap, MAX_BOXES, parseMap, redraw } from "./component-map.mjs";

const script = fileURLToPath(new URL("./component-map.mjs", import.meta.url));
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
  try {
    const file = join(dir, "shop.md");
    writeFileSync(file, doc());
    assert.equal(spawnSync(process.execPath, [script, "check", file]).status, 1);
    // Started through a symlink it must still run, not pass in silence.
    symlinkSync(dirname(script), join(dir, "linked"));
    assert.equal(spawnSync(process.execPath, [join(dir, "linked", "component-map.mjs"), "check", file]).status, 1);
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

// Runs the real command on one file and returns what it did to it.
function writeFile(body) {
  const dir = mkdtempSync(join(tmpdir(), "component-map-test-"));
  try {
    const file = join(dir, "shop.md");
    writeFileSync(file, body);
    const { status, stderr } = spawnSync(process.execPath, [script, "write", file], { encoding: "utf8" });
    return { status, stderr, after: readFileSync(file, "utf8") };
  } finally {
    rmSync(dir, { recursive: true });
  }
}
const CLOSED = "%% layout: TB\n```\n";

test("a Mermaid block may close with a longer fence, and its tables survive a write", () => {
  const { status, after } = writeFile(doc().replace(CLOSED, "%% layout: TB\n`````\n"));
  assert.equal(status, 0);
  assert.match(after, /flowchart TB[\s\S]*\n`````\n/);
  for (const line of [row("cart"), row("stock"), edge("shop/cart", "shop/stock")]) assert.ok(after.includes(line), line);
});

test("a fence that never closes is an error, and write leaves the doc alone", () => {
  // The second doc keeps a component table above the block, so only the fence is wrong.
  const open = doc().replace(CLOSED, "%% layout: TB\n");
  const tableFirst = `${doc().split("```mermaid")[0]}| Mã | Tên | Vấn đề | Trạng thái | Bước | Link |\n| --- | --- | --- | --- | --- | --- |\n${row("till")}\n\n\`\`\`mermaid${open.split("```mermaid")[1]}`;
  for (const body of [open, tableFirst]) {
    const { status, stderr, after } = writeFile(body);
    assert.equal(after, body);
    assert.equal(status, 1);
    assert.match(stderr, /shop\.md:\d+: this code block is never closed/);
  }
});

test("a Mermaid block that runs on to a later fence is an error, and write leaves the doc alone", () => {
  // The bare fence of the last block closes the Mermaid block, with the edge table inside it.
  const tables = doc({ edges: [] }).split("```\n")[1].split("## Quan hệ")[0];
  const edges = doc().split("## Quan hệ")[1];
  const body = `Mã bản đồ: \`shop\`\n${tables}\`\`\`mermaid\n%% layout: TB\n\n## Quan hệ${edges}\n\`\`\`\nnotes\n`;
  // Here only text and a code block follow, and the end of that block closes the Mermaid block.
  const prose = `Mã bản đồ: \`shop\`\n${tables}\`\`\`mermaid\n%% layout: TB\n\nHow to run it:\n\n\`\`\`sh\nmake\n\`\`\`\n`;
  for (const text of [body, prose]) {
    const { status, stderr, after } = writeFile(text);
    assert.equal(after, text);
    assert.equal(status, 1);
    assert.match(stderr, /shop\.md:\d+: the Mermaid block holds Markdown/);
  }
});

test("write refuses a map without components", () => {
  const body = doc({ rows: [], edges: [] });
  const { status, stderr, after } = writeFile(body);
  assert.equal(after, body);
  assert.equal(status, 1);
  assert.match(stderr, /no component table/);
});

test("a row that fell out of its table is reported, and write leaves the doc alone", () => {
  const separator = "| --- | --- | --- | --- | --- | --- |\n";
  const cases = [
    doc({ rows: [row("cart"), "", row("stock")], edges: [] }),
    doc({ rows: [row("cart"), row("stock").slice(2)], edges: [] }),
    doc({ edges: [edge("shop/cart", "shop/stock"), "", edge("shop/stock", "shop/cart")] }),
    doc({ edges: [] }).replace(separator, ""),
    doc().replace("| --- | --- | --- | --- |\n| `", "| `"),
  ];
  for (const body of cases) {
    const { status, stderr, after } = writeFile(body);
    assert.equal(after, body);
    assert.equal(status, 1);
    assert.match(stderr, /shop\.md:\d+: this table row is outside a table/);
  }
});

// A stand-in for the multica CLI: docs live in a JSON file, and an update needs the current revision.
const STUB = `#!/usr/bin/env node
const fs = require("node:fs");
const { join } = require("node:path");
const args = process.argv.slice(2);
const at = (flag) => args[args.indexOf(flag) + 1];
const file = join(__dirname, "docs.json");
const docs = JSON.parse(fs.readFileSync(file, "utf8"));
fs.appendFileSync(join(__dirname, "calls.log"), JSON.stringify(args) + "\\n");
if (at("--profile") !== "demo" || at("--output") !== "json") { console.error("missing flags"); process.exit(2); }
const doc = docs.find((d) => d.id === args[2]);
if (args[1] === "list" && at("--scope") === "workspace") console.log(JSON.stringify({ docs: docs.map(({ id, title }) => ({ id, title })) }));
else if (args[1] === "get") {
  console.log(JSON.stringify(doc));
} else if (args[1] === "update") {
  // "conflict" and "merge": someone else saved this doc after it was read.
  if (doc.busy === "conflict" || at("--base-revision") !== String(doc.revision)) { console.error("Error: the doc changed since revision " + at("--base-revision")); process.exit(1); }
  doc.content = fs.readFileSync(at("--content-file"), "utf8");
  if (doc.busy === "merge") doc.content = doc.content.replace("| Does its job | xong |", "| Loses items | xong |");
  doc.revision++;
  fs.writeFileSync(file, JSON.stringify(docs));
  console.log(JSON.stringify({ id: doc.id, revision: doc.revision }));
} else process.exit(2);
`;

function withDocs(docs, use) {
  const dir = mkdtempSync(join(tmpdir(), "component-map-test-"));
  try {
    writeFileSync(join(dir, "multica"), STUB);
    chmodSync(join(dir, "multica"), 0o755);
    writeFileSync(join(dir, "calls.log"), "");
    writeFileSync(join(dir, "docs.json"), JSON.stringify(docs));
    const env = { ...process.env, PATH: [dir, dirname(process.execPath), process.env.PATH].join(delimiter) };
    const run = (command) => spawnSync(process.execPath, [script, command, "--docs", "--profile", "demo"], { encoding: "utf8", env });
    const saved = () => Object.fromEntries(JSON.parse(readFileSync(join(dir, "docs.json"), "utf8")).map((d) => [d.id, d]));
    const calls = () => readFileSync(join(dir, "calls.log"), "utf8").trim().split("\n").map((line) => JSON.parse(line));
    use({ run, saved, calls });
  } finally {
    rmSync(dir, { recursive: true });
  }
}
const bank = () => doc({ id: "bank", rows: [row("pay").replace("shop/", "bank/")], edges: [] });

test("--docs reads every doc and saves only the redrawn maps, on the revision it read", () => {
  const notes = "# Notes\n\n```mermaid\nflowchart TB\n```\n";
  withDocs([{ id: "d1", title: "Shop", content: doc(), revision: 4 }, { id: "d2", title: "Notes", content: notes, revision: 1 }], ({ run, saved, calls }) => {
    assert.equal(run("check").status, 1);
    assert.deepEqual(calls().map((args) => args[1]), ["list", "get", "get"]);
    const written = run("write");
    assert.equal(written.status, 0, written.stderr);
    assert.match(written.stdout, /redrew Shop\n1 maps, 2 components, 1 edges, 0 problems/);
    assert.equal(saved().d1.content, drawn());
    assert.equal(saved().d1.revision, 5);
    assert.equal(saved().d2.content, notes);
    assert.equal(run("check").status, 0);
    run("write");
    assert.equal(calls().filter((args) => args[1] === "update").length, 1);
  });
});

test("--docs goes on after a refused update, reports it and fails", () => {
  const broken = bank().replaceAll("bank", "post").replace(CLOSED, "%% layout: TB\n");
  withDocs([
    { id: "d1", title: "Shop", content: doc(), revision: 4, busy: "conflict" },
    { id: "d2", title: "Post", content: broken, revision: 2 },
    { id: "d3", title: "Bank", content: bank(), revision: 7 },
  ], ({ run, saved, calls }) => {
    const { status, stdout, stderr } = run("write");
    assert.equal(status, 1);
    assert.match(stderr, /^Shop: write failed: Error: the doc changed since revision 4$/m);
    assert.equal(saved().d1.content, doc());
    assert.equal(saved().d2.content, broken);
    assert.match(stdout, /redrew Bank/);
    assert.doesNotMatch(stdout, /redrew Shop/);
    assert.match(saved().d3.content, /flowchart TB/);
    assert.deepEqual(calls().filter((args) => args[1] === "update").map((args) => args[2]), ["d1", "d3"]);
  });
});

test("--docs checks what the server saved, not what it sent", () => {
  withDocs([{ id: "d1", title: "Shop", content: doc(), revision: 4, busy: "merge" }], ({ run }) => {
    const { status, stderr } = run("write");
    assert.equal(status, 1);
    assert.match(stderr, /Shop: the diagram differs from its tables/);
  });
});
