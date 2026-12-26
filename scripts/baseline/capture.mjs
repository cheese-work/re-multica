// Captures one rendered screen as a standalone HTML file and measures it against the app.
// Usage: node scripts/baseline/capture.mjs <config.json>
// config: { base, token?, path, width, height, out, ready: "selector", storage?: {} } (see screens.mjs)
import { chromium } from "@playwright/test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { serialize } from "./serialize.mjs";
import { compare } from "./compare.mjs";

const cfg = JSON.parse(readFileSync(process.argv[2], "utf8"));
mkdirSync(cfg.out, { recursive: true });
const view = { viewport: { width: cfg.width, height: cfg.height }, deviceScaleFactor: 2, colorScheme: "dark", reducedMotion: "reduce" };
const shot = { animations: "disabled", caret: "hide", scale: "device" };

// BASELINE_CHROMIUM points at an already installed browser when the pinned one is missing.
const browser = await chromium.launch({ executablePath: process.env.BASELINE_CHROMIUM || undefined });
const app = await browser.newContext({ ...view, baseURL: cfg.base });
await app.addInitScript((items) => {
  for (const [key, value] of Object.entries(items)) localStorage.setItem(key, value);
}, { theme: "dark", "multica:chat:isOpen": "false", ...(cfg.token && { multica_token: cfg.token }), ...cfg.storage });
const page = await app.newPage();
// One fixed clock: running timers would otherwise move between the screenshot and the capture.
await page.clock.setFixedTime(new Date());
await page.goto(cfg.path, { waitUntil: "domcontentloaded", timeout: 60000 });
await page.locator(cfg.ready).filter({ visible: true }).first().waitFor({ timeout: 60000 }).catch(async (error) => {
  await page.screenshot({ ...shot, path: `${cfg.out}/failed.png` }); // shows why the screen never got ready
  throw error;
});
await page.waitForLoadState("networkidle", { timeout: 20000 }).catch(() => {});
await page.evaluate(() => document.fonts.ready);
await page.waitForTimeout(2500);
await page.evaluate(() => document.activeElement?.blur());
await page.screenshot({ ...shot, path: `${cfg.out}/app.png` });

const { html, urls, warnings } = await page.evaluate(serialize);
let standalone = html;
// Longest first, so a URL that prefixes another one is not replaced inside it.
for (const url of [...urls].sort((a, b) => b.length - a.length)) {
  const res = await app.request.get(url);
  if (!res.ok()) {
    warnings.push(`asset ${res.status()} ${url}`);
    continue;
  }
  const type = (res.headers()["content-type"] || "application/octet-stream").split(";")[0];
  const data = `data:${type};base64,${(await res.body()).toString("base64")}`;
  standalone = standalone.split(url.replaceAll("&", "&amp;")).join(data).split(url).join(data);
}
writeFileSync(`${cfg.out}/frame.html`, standalone);

// The frame must stand alone: no scripts and no network.
const alone = await browser.newContext({ ...view, javaScriptEnabled: false });
await alone.route(/^https?:/, (route) => {
  warnings.push(`frame requested ${route.request().url()}`);
  return route.abort();
});
const frame = await alone.newPage();
await frame.setContent(standalone, { waitUntil: "load" });
await frame.waitForTimeout(1500);
await frame.screenshot({ ...shot, path: `${cfg.out}/frame.png` });

const result = await compare(browser, `${cfg.out}/app.png`, `${cfg.out}/frame.png`, `${cfg.out}/diff.png`);
await browser.close();
const report = { path: cfg.path, width: cfg.width, height: cfg.height, bytes: standalone.length, ...result, warnings };
writeFileSync(`${cfg.out}/report.json`, JSON.stringify(report, null, 2));
console.log(JSON.stringify(report, null, 2));
if (result.equalPercent < 99.99) process.exitCode = 1;
