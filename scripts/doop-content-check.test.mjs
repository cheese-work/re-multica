import assert from "node:assert/strict";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { chromium } from "@playwright/test";
import { checkFrames, findings } from "./doop-content-check.mjs";

const fixtureDirectory = new URL("./fixtures/doop-content/", import.meta.url);

async function readManifest(name) {
  return JSON.parse(await readFile(new URL(`${name}.json`, fixtureDirectory), "utf8"));
}

test("replays rejected exports and the owner-selected control in Chromium", async t => {
  const browser = await chromium.launch({ executablePath: process.env.DOOP_CHROMIUM });
  t.after(() => browser.close());
  const replay = manifest => checkFrames(browser, manifest, fileURLToPath(fixtureDirectory));

  const rc1397Manifest = await readManifest("v1");
  const rc1397 = await replay(rc1397Manifest);
  assert.ok(rc1397[0].findings.includes("start frame does not open the intended product screen"));
  assert.ok(rc1397[1].findings.includes("main data: 2/180 items"));
  assert.ok(rc1397[2].findings.includes("graph: 3/8 visible nodes, 1/1 detached edges"));

  const graphFrame = rc1397Manifest.frames[2];
  assert.ok(findings({ ...graphFrame, graph: { ...graphFrame.graph, minNodes: 3 } }, rc1397[2].actual)
    .includes("graph: 3/3 visible nodes, 1/1 detached edges"));

  const rc1409Manifest = await readManifest("rc1409-v1");
  const [rc1409] = await replay(rc1409Manifest);
  assert.deepEqual(rc1409.findings, [
    "main data: 12/73 items",
    "card grid: 5/5 cards share the same structure",
    'card grid: action "mở thư mục" is repeated on 5 cards',
  ]);
  const [requirements] = rc1409Manifest.frames;
  const { cardGrid, ...undeclared } = requirements;
  await assert.rejects(replay({ ...rc1409Manifest, frames: [undeclared] }), /Declare cardGrid/);
  assert.deepEqual(findings(requirements, { ...rc1409.actual, items: requirements.expectedItems }),
    rc1409.findings.slice(1));

  const accepted = await readManifest("accepted");
  const [control] = await replay(accepted);
  assert.equal(control.actual.visible, 8);
  assert.deepEqual(control.findings, []);

  accepted.frames[0].content = "body";
  await assert.rejects(replay(accepted), /Content selectors must point to visible UI inside the page/);
  rc1409Manifest.frames[0].content = "main";
  await assert.rejects(replay(rc1409Manifest), /Content selectors must point to visible UI inside the page/);
});

test("reports large empty areas and a graph with missing edges", () => {
  const frame = { startHeading: "Search", expectedItems: 12, minVisible: 4, graph: { minNodes: 4 } };
  const visual = { heading: "Search", testerIndex: false, items: 12, visible: 4,
    emptyShare: 0.41, nodes: 4, edges: 0, detached: 0 };
  assert.deepEqual(findings(frame, visual), [
    "an empty band exceeds 40% of the viewport",
    "graph: 4/4 visible nodes, 0/0 detached edges",
  ]);
  assert.deepEqual(findings(frame, { ...visual, emptyShare: 0.4, edges: 3 }), []);
});

test("a viewport-sized wrapper cannot hide empty space", async t => {
  const directory = await mkdtemp(join(tmpdir(), "doop-wrapper-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const browser = await chromium.launch({ executablePath: process.env.DOOP_CHROMIUM });
  t.after(() => browser.close());
  await writeFile(join(directory, "wrapper.html"), `
    <style>body { margin: 8px } .wrap { height: 90vh } h1 { margin: 0 }</style>
    <div class="wrap"><h1>Docs</h1><ul><li>Example page</li></ul></div>
  `);
  const frame = {
    file: "wrapper.html", width: 800, height: 600, heading: "h1", startHeading: "Docs",
    items: "li", expectedItems: 1, minVisible: 1, cardGrid: false, content: ".wrap, h1, li",
  };
  const [result] = await checkFrames(browser, { revision: "test", frames: [frame] }, directory);
  assert.deepEqual(result.findings, ["an empty band exceeds 40% of the viewport"]);
});
