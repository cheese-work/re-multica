import { readFile } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { pathToFileURL } from "node:url";

function measure({ heading, items, content, graph, cardGrid, width, height }) {
  const top = document.querySelector(heading)?.textContent.trim() ?? "";
  const controls = [...document.querySelectorAll("a, button, [role=button]")];
  const testerIndex = controls.some(el =>
    /mã kiểm thử|điều kiện trước khi viết code|test (?:case|scenario)\s*\d/i.test(el.textContent));
  const rendered = selector => [...document.querySelectorAll(selector)].filter(el => {
    const box = el.getBoundingClientRect();
    return box.width > 0 && box.height > 0 && el.checkVisibility({ visibilityProperty: true });
  });
  const onScreen = el => {
    const box = el.getBoundingClientRect();
    return box.top < height && box.bottom > 0 && box.left < width && box.right > 0;
  };
  const entries = rendered(items);
  const contentElements = rendered(content);
  if (contentElements.some(el => el.matches("html, body, main, [role=main]"))) {
    throw new Error("Content selectors must point to visible UI inside the page");
  }
  const onScreenContent = contentElements.filter(onScreen);
  const blocks = onScreenContent.filter(el =>
    !onScreenContent.some(child => child !== el && el.contains(child)))
    .map(el => el.getBoundingClientRect())
    .filter(box => {
      // Wrappers covering the viewport, including small gutters, cannot prove density.
      const coveredWidth = Math.min(width, box.right) - Math.max(0, box.left);
      const coveredHeight = Math.min(height, box.bottom) - Math.max(0, box.top);
      return coveredWidth < width * 0.95 || coveredHeight < height * 0.95;
    });
  function emptyBand(from, to, extent) {
    const ranges = blocks.map(box => [Math.max(0, box[from]), Math.min(extent, box[to])])
      .sort((a, b) => a[0] - b[0]);
    let previous = 0;
    let gap = 0;
    for (const [start, end] of ranges) {
      gap = Math.max(gap, start - previous);
      previous = Math.max(previous, end);
    }
    return Math.max(gap, extent - previous) / extent;
  }
  const emptyShare = Math.max(emptyBand("top", "bottom", height), emptyBand("left", "right", width));

  const nodes = graph ? rendered(graph.nodes).filter(onScreen) : [];
  const edges = graph ? [...document.querySelectorAll(graph.edges)] : [];
  const detached = edges.filter(edge => {
    if (!(edge instanceof SVGGeometryElement) || !edge.getScreenCTM() || !edge.getTotalLength()) return true;
    if (edge instanceof SVGPathElement && (edge.getAttribute("d")?.match(/[mM]/g)?.length ?? 0) > 1) {
      return true;
    }
    const endpoints = [0, edge.getTotalLength()].map(distance =>
      edge.getPointAtLength(distance).matrixTransform(edge.getScreenCTM()));
    const touching = ({ x, y }) => nodes.filter(node => {
      const box = node.getBoundingClientRect();
      const tolerance = 3;
      return x >= box.left - tolerance && x <= box.right + tolerance &&
        y >= box.top - tolerance && y <= box.bottom + tolerance;
    });
    const [from, to] = endpoints.map(touching);
    return !from.some(source => to.some(target => target !== source));
  }).length;

  let cardMetrics;
  if (cardGrid) {
    const cards = rendered(cardGrid.cards);
    const labels = new Set(rendered(cardGrid.actionLabels));
    const shapes = new Map();
    const actions = new Map();
    const structure = el => `${el.localName}:${el.getAttribute("role") ?? ""}`;
    for (const card of cards) {
      // Repeated rows inside a section count as one kind of child.
      const shape = JSON.stringify([...card.children].map(section => [
        structure(section), ...new Set([...section.children].map(structure)),
      ]));
      shapes.set(shape, (shapes.get(shape) ?? 0) + 1);

      const cardActions = new Set([...card.querySelectorAll(cardGrid.actionLabels)]
        .filter(el => labels.has(el))
        .map(el => (el.getAttribute("aria-label") || el.textContent).trim()
          .replace(/\s+/g, " ").toLocaleLowerCase("vi"))
        .filter(Boolean));
      for (const action of cardActions) actions.set(action, (actions.get(action) ?? 0) + 1);
    }
    const [actionLabel, actionCount = 0] = [...actions].sort((a, b) => b[1] - a[1])[0] ?? [];
    cardMetrics = { cards: cards.length, matchingCards: Math.max(0, ...shapes.values()), actionLabel, actionCount };
  }

  return { heading: top, testerIndex, items: entries.length, visible: entries.filter(onScreen).length,
    emptyShare, nodes: nodes.length, edges: edges.length, detached, cardMetrics };
}

export function findings(frame, actual) {
  const issues = [];
  if (frame.startHeading && (actual.heading !== frame.startHeading || actual.testerIndex)) {
    issues.push("start frame does not open the intended product screen");
  }
  if (actual.items < frame.expectedItems) issues.push(`main data: ${actual.items}/${frame.expectedItems} items`);
  if (actual.visible < frame.minVisible) issues.push(`visible items: ${actual.visible}/${frame.minVisible}`);
  if (actual.emptyShare > 0.4) issues.push("an empty band exceeds 40% of the viewport");
  if (frame.graph && (actual.nodes < frame.graph.minNodes || !actual.edges || actual.detached)) {
    issues.push(`graph: ${actual.nodes}/${frame.graph.minNodes} visible nodes, ${actual.detached}/${actual.edges} detached edges`);
  }
  if (frame.cardGrid) {
    const metrics = actual.cardMetrics;
    if (!metrics?.cards) {
      issues.push("card grid selectors matched no rendered cards");
    } else {
      if (metrics.matchingCards >= 5 && metrics.matchingCards / metrics.cards >= 0.8) {
        issues.push(`card grid: ${metrics.matchingCards}/${metrics.cards} cards share the same structure`);
      }
      if (metrics.actionCount >= 5) {
        issues.push(`card grid: action "${metrics.actionLabel}" is repeated on ${metrics.actionCount} cards`);
      }
    }
  }
  return issues;
}

export async function checkFrames(browser, manifest, base) {
  if (!manifest.revision || !Array.isArray(manifest.frames) ||
      manifest.frames.filter(frame => frame.startHeading).length !== 1) {
    throw new Error("Provide the exact revision and exactly one product start frame");
  }
  if (!manifest.frames.some(frame => frame.expectedItems > 0 && frame.minVisible > 0)) {
    throw new Error("Provide a main screen with numeric targets from the design brief");
  }
  const records = [];
  for (const frame of manifest.frames) {
    for (const name of ["width", "height", "expectedItems", "minVisible"]) {
      if (!Number.isInteger(frame[name]) || frame[name] < (name.includes("Items") || name === "minVisible" ? 0 : 1)) {
        throw new Error(`Invalid ${name} for ${frame.file}`);
      }
    }
    if ((frame.startHeading || frame.cardGrid !== undefined) &&
        frame.cardGrid !== false &&
        (typeof frame.cardGrid?.cards !== "string" || !frame.cardGrid.cards.trim() ||
         typeof frame.cardGrid?.actionLabels !== "string" || !frame.cardGrid.actionLabels.trim())) {
      throw new Error(`Declare cardGrid selectors or cardGrid: false for ${frame.file}`);
    }
    if (!frame.items || !frame.content || (frame.startHeading && !frame.heading) ||
        (frame.graph && (!frame.graph.nodes || !frame.graph.edges ||
        !Number.isInteger(frame.graph.minNodes) || frame.graph.minNodes < 2))) {
      throw new Error(`Missing measurement selectors for ${frame.file}`);
    }
    const page = await browser.newPage({
      javaScriptEnabled: false, viewport: { width: frame.width, height: frame.height },
    });
    try {
      await page.route("**/*", request => request.abort());
      await page.setContent(await readFile(resolve(base, frame.file), "utf8"));
      const actual = await page.evaluate(measure, frame);
      records.push({ file: frame.file, actual, findings: findings(frame, actual) });
    } finally {
      await page.close();
    }
  }
  return records;
}

async function main() {
  const manifestFile = process.argv[2];
  if (!manifestFile) throw new Error("Usage: node scripts/doop-content-check.mjs MANIFEST.json");
  const manifest = JSON.parse(await readFile(manifestFile, "utf8"));
  const { chromium } = await import("@playwright/test");
  const browser = await chromium.launch({ executablePath: process.env.DOOP_CHROMIUM });
  try {
    const frames = await checkFrames(browser, manifest, dirname(manifestFile));
    console.log(JSON.stringify({ revision: manifest.revision, frames }, null, 2));
    if (frames.some(frame => frame.findings.length)) process.exitCode = 1;
  } finally {
    await browser.close();
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  await main().catch(error => {
    console.error(error.message);
    process.exitCode = 2;
  });
}
