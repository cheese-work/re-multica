import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { readFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import test from "node:test";
import { pathToFileURL } from "node:url";
import { promisify } from "node:util";
import { chromium } from "@playwright/test";

// Serve a clean checkout of the parent of the Stop UI merge on loopback.
// The output directory receives the two original screenshots and their comparison.
const [url, checkout, output] = (process.env.STOP_PREVIEW_REPLAY ?? "").split("|");
test("the shipped Stop design compares with the working Pause form from main", {
  skip: !url || !checkout || !output,
  timeout: 180_000,
}, async () => {
  const reportPath = resolve(output, "report.json");
  await promisify(execFile)(process.execPath, [
    "scripts/capture-upstream-ui.mjs", url, reportPath, "approval",
    "settings-workspace", "owner", "1440", checkout,
  ]);
  const report = JSON.parse(await readFile(reportPath, "utf8"));
  const { current_page: current } = report;
  assert.equal(current.commit, "8cc7b73b9f7273fc6933dbc0de8b209816604976");
  assert.equal(current.route, "/settings?tab=workspace");
  assert.ok(current.controls.includes("Pause"));
  const artifacts = dirname(reportPath);
  const screenshot = join(artifacts, "approval", current.screenshot);
  const snapshot = await readFile(screenshot.replace(/\.png$/, ".aria.yml"), "utf8");
  assert.match(snapshot, /textbox "Reason \(optional\)"/);
  assert.match(snapshot, /combobox "Ends"/);
  assert.match(snapshot, /button "Pause"/);
  assert.doesNotMatch(snapshot, /button "Turn on Stop"/);

  const browser = await chromium.launch({ executablePath: process.env.UI_CHROMIUM_EXECUTABLE });
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    await page.route(/^https?:/, route => route.abort());
    await page.goto(pathToFileURL(resolve("design/one-app/approved/frames/stop-off-1440.html")).href);
    assert.ok(await page.getByRole("button", { name: "Turn on Stop" }).isVisible());
    const draft = await page.screenshot({ path: join(artifacts, "stop-off-1440.png"), fullPage: true });
    const before = await readFile(screenshot);
    await page.setContent(`<html lang="vi"><style>
      body { margin: 16px; font: 16px system-ui; background: #f3f4f6; color: #17202a; }
      main { display: grid; grid-template-columns: 1fr 1fr; align-items: start; gap: 16px; }
      figure { margin: 0; min-width: 0; } figcaption { margin-bottom: 8px; }
      img { width: 100%; display: block; }
      </style><main>
      <figure><figcaption>Trang hiện tại · ${current.commit.slice(0, 8)}</figcaption>
      <img alt="Settings General with the Pause form" src="data:image/png;base64,${before.toString("base64")}"></figure>
      <figure><figcaption>Bản nháp Stop</figcaption>
      <img alt="Approved Stop draft" src="data:image/png;base64,${draft.toString("base64")}"></figure>
      </main></html>`);
    await page.screenshot({ path: join(artifacts, "stop-pause-comparison.png"), fullPage: true });
  } finally {
    await browser.close();
  }
});
