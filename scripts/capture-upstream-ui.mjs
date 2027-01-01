import { chromium } from "@playwright/test";
import { mkdir, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { user, workspace, projectId, uiResponse } from "../e2e/fixtures/upstream-ui.mjs";

const [url, reportPath, side] = process.argv.slice(2);
if (!url || !reportPath || !["base", "head"].includes(side)) {
  throw new Error("Usage: node scripts/capture-upstream-ui.mjs <url> <report.json> <base|head>");
}
const origin = new URL(url).origin;
const output = join(dirname(reportPath), side);
const roles = new Set([
  "button", "link", "heading", "tab", "textbox", "combobox", "checkbox",
  "switch", "radio", "columnheader", "menuitem", "menuitemcheckbox", "menuitemradio",
]);

async function visibleControls(page, width, height) {
  const session = await page.context().newCDPSession(page);
  try {
    const { nodes } = await session.send("Accessibility.getFullAXTree");
    const controls = [];
    for (const node of nodes) {
      const role = node.role?.value;
      const name = node.name?.value;
      if (node.ignored || !name || !roles.has(role) || !node.backendDOMNodeId) continue;
      const element = await session.send("DOM.resolveNode", { backendNodeId: node.backendDOMNodeId });
      const objectId = element.object.objectId;
      if (!objectId) continue;
      const { result } = await session.send("Runtime.callFunctionOn", {
        objectId,
        returnByValue: true,
        functionDeclaration: `function(width, height) {
          if (!(this instanceof Element) || !this.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return;
          const box = this.getBoundingClientRect();
          let left = Math.max(box.left, 0), top = Math.max(box.top, 0);
          let right = Math.min(box.right, width), bottom = Math.min(box.bottom, height);
          for (let parent = this.parentElement; parent; parent = parent.parentElement) {
            const style = getComputedStyle(parent);
            const clip = parent.getBoundingClientRect();
            if (style.overflowX !== "visible") {
              left = Math.max(left, clip.left);
              right = Math.min(right, clip.right);
            }
            if (style.overflowY !== "visible") {
              top = Math.max(top, clip.top);
              bottom = Math.min(bottom, clip.bottom);
            }
          }
          if (right - left >= 2 && bottom - top >= 2) {
            return { x: left, y: top, width: right - left, height: bottom - top };
          }
        }`,
        arguments: [{ value: width }, { value: height }],
      });
      if (result.value) controls.push({ role, name, ...result.value });
    }
    return controls;
  } finally {
    await session.detach();
  }
}

const screens = [
  ["project-overview", `projects/${projectId}?tab=overview`, /(?:acme-example\/)?launch-kit/],
  ["project-issues", `projects/${projectId}?tab=issues`, /Review release notes/],
  ["issue", "issues/PERF-1", /Review release notes/],
  ["inbox", "inbox", /Release review update|Review release notes/],
  ["list", "issues", /Review release notes/],
  ["board", "issues", /Review release notes/],
  ["chat", "chat", /New chat|Chat/i],
  ["agents", "agents", /All agents|New agent/i],
  ["runtimes", "runtimes", /(?:All runtimes|Release workstation)/i],
  ["settings", "settings", /Profile|Account|Settings/i],
  ["docs", "docs", /Release playbook/i],
  ["pull-requests", "pull-requests", /Pull requests/i],
];

await mkdir(output, { recursive: true });
const captures = {};
const invalid = [];
const browser = await chromium.launch({
  executablePath: process.env.UI_CHROMIUM_EXECUTABLE,
});
try {
  for (const width of [1440, 390]) {
    for (const colorScheme of ["light", "dark"]) {
      const context = await browser.newContext({
        viewport: { width, height: width === 390 ? 844 : 900 }, locale: "en-US",
        colorScheme, reducedMotion: "reduce", serviceWorkers: "block",
      });
      try {
        await context.addCookies([
          { name: "multica_logged_in", value: "1", url: origin },
          { name: "last_workspace_slug", value: workspace.slug, url: origin },
        ]);
        await context.addInitScript((userId) => {
          localStorage.setItem("multica:chat:floatingChatEnabled", "false");
          localStorage.setItem("multica_projects_feature_intro_seen", JSON.stringify({
            state: { seenByUserId: { [userId]: true } }, version: 0,
          }));
        }, user);
        let missing;
        await context.route("**/*", async (route) => {
          const url = new URL(route.request().url());
          if (url.origin !== origin) return route.abort();
          if (!url.pathname.startsWith("/api/")) return route.continue();
          const body = uiResponse(url.pathname);
          if (body === undefined) missing?.add(url.pathname);
          return route.fulfill({ status: body === undefined ? 404 : 200, json: body ?? {} });
        });
        await context.routeWebSocket((url) => url.pathname === "/ws", (wsRoute) => wsRoute.onMessage(() => {}));
        for (const [name, path, ready] of screens) {
          const page = await context.newPage();
          missing = new Set();
          const errors = [];
          page.on("pageerror", (error) => errors.push(error.message));
          try {
            const response = await page.goto(`${origin}/${workspace.slug}/${path}`, { waitUntil: "domcontentloaded", timeout: 30000 });
            if (side === "base" && name === "pull-requests" && response?.status() === 404) continue;
            if (!response?.ok() || !new URL(page.url()).pathname.startsWith(`/${workspace.slug}/`)) {
              throw new Error(`Navigation ended at ${page.url()} (${response?.status()})`);
            }
            await page.getByText(ready).filter({ visible: true }).first().waitFor({ state: "visible", timeout: 6000 });
            if (name === "list" || name === "board") {
              await page.getByRole("button", { name: "Display", exact: true }).click();
              await page.getByRole("button", { name: new RegExp(`^${name}$`, "i") }).click({ timeout: 6000 });
              await page.keyboard.press("Escape");
              if (name === "board") await page.locator('[data-mc="board-column"]').first().waitFor();
            }
            await page.locator(`html.${colorScheme}`).waitFor({ state: "attached" });
            await page.evaluate(async () => {
              await document.fonts.ready;
              await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)));
            });
            if (errors.length) throw new Error(errors.join(", "));
            captures[`${name}-${width}-${colorScheme}`] = await visibleControls(page, width, width === 390 ? 844 : 900);
            const stem = `${output}/${name}-${width}-${colorScheme}`;
            await page.screenshot({ path: `${stem}.png`, animations: "disabled" });
            await writeFile(`${stem}.aria.yml`, await page.locator("body").ariaSnapshot());
            console.log(name, width, colorScheme, "captured");
          } catch (error) {
            const reason = `${name}-${width}-${colorScheme}: ${error.message.split("\n")[0]}`;
            invalid.push(reason);
            console.error(reason, { unseeded: [...missing] });
          } finally {
            await page.close();
          }
        }
      } finally {
        await context.close();
      }
    }
  }
} finally {
  await browser.close();
}

await writeFile(reportPath, JSON.stringify({ captures, status: invalid.length ? "invalid" : "ok", invalid }, null, 2));
if (invalid.length) process.exitCode = 1;
