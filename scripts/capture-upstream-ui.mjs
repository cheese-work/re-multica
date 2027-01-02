import { execFileSync } from "node:child_process";
import { chromium } from "@playwright/test";
import { mkdir, writeFile } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { captureUiScreen } from "./ui-compare-capture.mjs";
import { user, workspace, projectId, setUpstreamUiClock, uiResponse } from "../e2e/fixtures/upstream-ui.mjs";

const [url, reportPath, side, screen, role, viewport, checkout] = process.argv.slice(2);
if (!url || !reportPath || !["base", "head", "approval"].includes(side)) {
  throw new Error("Usage: node scripts/capture-upstream-ui.mjs <url> <report.json> <base|head> | <url> <report.json> approval <screen> <role> <width> <main-checkout>");
}
const origin = new URL(url).origin;
const output = join(dirname(reportPath), side);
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

const approval = side === "approval";
const workspaceSettings = ["settings-workspace", "settings?tab=workspace", /Workspace logo/i];
let selectedScreens = screens;
let commit;
if (approval) {
  selectedScreens = [...screens, workspaceSettings].filter(([name]) => name === screen);
  if (!selectedScreens.length || !["owner", "admin", "member", "guest"].includes(role) ||
      !/^\d+$/.test(viewport ?? "") || Number(viewport) < 1 || Number(viewport) > 4096 || !checkout ||
      origin !== url.replace(/\/$/, "") || !["127.0.0.1", "localhost", "[::1]"].includes(new URL(url).hostname)) {
    throw new Error("Approval capture requires a local build, known screen, workspace role, viewport and main checkout");
  }
  const git = (...args) => execFileSync("git", ["-C", checkout, ...args], { encoding: "utf8" }).trim();
  commit = git("rev-parse", "HEAD");
  git("merge-base", "--is-ancestor", commit, "origin/main");
  if (git("status", "--porcelain")) throw new Error("Capture from a clean main revision");
}

await mkdir(output, { recursive: true });
const captures = {};
const invalid = [];
let currentPage;
const browser = await chromium.launch({
  executablePath: process.env.UI_CHROMIUM_EXECUTABLE,
});
try {
  for (const width of approval ? [Number(viewport)] : [1440, 390]) {
    for (const colorScheme of approval ? ["light"] : ["light", "dark"]) {
      const context = await browser.newContext({
        viewport: { width, height: width === 390 ? 844 : 900 }, locale: "en-US",
        colorScheme, reducedMotion: "reduce", serviceWorkers: "block",
      });
      try {
        await setUpstreamUiClock(context);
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
          const body = uiResponse(url.pathname, role);
          if (body === undefined) missing?.add(url.pathname);
          return route.fulfill({ status: body === undefined ? 404 : 200, json: body ?? {} });
        });
        await context.routeWebSocket((url) => url.pathname === "/ws", (wsRoute) => wsRoute.onMessage(() => {}));
        for (const [name, path, ready] of selectedScreens) {
          const page = await context.newPage();
          missing = new Set();
          const errors = [];
          page.on("pageerror", (error) => errors.push(error.message));
          try {
            const response = await page.goto(`${origin}/${workspace.slug}/${path}`, { waitUntil: "domcontentloaded", timeout: approval ? 120000 : 30000 });
            if (side === "base" && name === "pull-requests" && response?.status() === 404) continue;
            if (!response?.ok() || !new URL(page.url()).pathname.startsWith(`/${workspace.slug}/`)) {
              throw new Error(`Navigation ended at ${page.url()} (${response?.status()})`);
            }
            if (approval) {
              const expected = new URL(`/${workspace.slug}/${path}`, origin);
              const actual = new URL(page.url());
              if (actual.pathname !== expected.pathname || actual.search !== expected.search) {
                throw new Error(`Expected ${expected.pathname}${expected.search}, got ${actual.pathname}${actual.search}`);
              }
              await page.addStyleTag({ content: "nextjs-portal { display: none }" });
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
            const stem = `${output}/${name}-${width}-${colorScheme}`;
            captures[`${name}-${width}-${colorScheme}`] = await captureUiScreen(page, `${stem}.png`);
            if (approval) {
              const controls = captures[`${name}-${width}-${colorScheme}`];
              currentPage = {
                route: `/${path}`, role, width, commit, screenshot: basename(`${stem}.png`),
                controls: [...new Set(controls.filter(control => !["heading", "link"].includes(control.role))
                  .map(control => control.name))].slice(0, 100),
              };
            }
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

await writeFile(reportPath, JSON.stringify({ captures, current_page: invalid.length ? undefined : currentPage, status: invalid.length ? "invalid" : "ok", invalid }, null, 2));
if (invalid.length) process.exitCode = 1;
