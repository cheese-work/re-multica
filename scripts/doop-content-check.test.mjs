import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { findings } from "./doop-content-check.mjs";

const fixtures = JSON.parse(await readFile(new URL("./fixtures/doop-content.json", import.meta.url)));

for (const fixture of fixtures) {
  test(`${fixture.source} preserves the expected content verdict`, () => {
    for (const frame of fixture.frames) {
      assert.deepEqual(findings(frame.requirements, frame.actual), frame.findings);
    }
  });
}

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

test("card structure and repeated actions remain independent of data scale", () => {
  const frame = fixtures.find(fixture => fixture.source === "RC-1409").frames[0];
  const actual = { ...frame.actual, items: frame.requirements.expectedItems };
  assert.deepEqual(findings(frame.requirements, actual), frame.findings.slice(1));
  assert.deepEqual(findings(frame.requirements, {
    ...actual, cardMetrics: { ...actual.cardMetrics, matchingCards: 4, actionCount: 4 },
  }), []);
});
