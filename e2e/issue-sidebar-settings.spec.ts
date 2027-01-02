import { readFileSync } from "node:fs";
import { expect, test } from "@playwright/test";
import pg from "pg";
import { createTestApi, loginAsDefault, signIn, waitForPageText } from "./helpers";

for (const height of [360, 900]) {
  test(`sidebar settings contain switch hit areas at ${height}px height`, async ({ page }) => {
    await page.setViewportSize({ width: 1440, height });
    const api = await createTestApi();
    try {
      const issue = await api.createIssue("Sidebar settings overflow regression");
      const slug = await loginAsDefault(page);
      await page.goto(`/${slug}/issues/${issue.identifier}`, { waitUntil: "domcontentloaded" });
      await waitForPageText(page, issue.title);
      await page.getByRole("button", { name: "Customize sidebar", exact: true }).click();
      const settings = page.getByRole("dialog");
      const list = settings.locator("ul");
      await expect(list).toBeVisible();
      await expect.poll(() => list.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);

      if (height === 360) {
        await list.hover();
        await page.mouse.wheel(0, 1000);
        await expect.poll(() => list.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
      }
      const toggle = settings.getByRole("switch", { name: "Metadata", exact: true });
      await toggle.scrollIntoViewIfNeeded();
      await toggle.focus();
      await page.keyboard.press("Space");
      await expect(toggle).not.toBeChecked();
      await settings.getByRole("button", { name: "Reset", exact: true }).click();
      await expect(toggle).toBeChecked();
      await page.keyboard.press("Escape");
      await expect(settings).toBeHidden();
    } finally {
      await api.cleanup();
    }
  });
}

const ru = (namespace: string) =>
  JSON.parse(readFileSync(new URL(`../packages/views/locales/ru/${namespace}.json`, import.meta.url), "utf8"));

// The longest row: a sub-issue, the Russian comment count, and both actions,
// which touch screens always show.
test("a queued run keeps its wait reason in reach on a 320px touch screen", async ({ browser, baseURL }) => {
  if (!baseURL) throw new Error("The queued run regression requires a baseURL");
  const api = await createTestApi();
  const db = new pg.Client(process.env.DATABASE_URL);
  await db.connect();
  const context = await browser.newContext({ baseURL, viewport: { width: 320, height: 720 }, hasTouch: true, isMobile: true });
  try {
    const parent = await api.createIssue("Queued run row");
    const child = await api.createIssue("Queued run sub-issue", { parent_issue_id: parent.id });
    const agent = await api.createAgent("Queued row agent");
    await db.query("UPDATE agent_runtime SET status = 'offline' WHERE id = (SELECT runtime_id FROM agent WHERE id = $1)", [agent.id]);
    await db.query(
      `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, trigger_summary, coalesced_comment_ids)
       SELECT id, runtime_id, $2, 'queued', 'Check the export button', ARRAY(SELECT gen_random_uuid() FROM generate_series(1, 5))
       FROM agent WHERE id = $1`,
      [agent.id, child.id],
    );
    const slug = (await api.getWorkspaces())[0]!.slug;
    await signIn(context, api.getToken());
    await context.addCookies([{ name: "multica-locale", value: "ru", url: baseURL }]);
    await context.addInitScript(() =>
      localStorage.setItem("multica_execution_log", JSON.stringify({ state: { includeSubIssues: true }, version: 0 })));
    const page = await context.newPage();
    await page.goto(`/${slug}/issues/${parent.identifier}`, { waitUntil: "domcontentloaded" });
    await page.getByRole("button", { name: ru("issues").detail.sidebar_tooltip, exact: true }).tap({ timeout: 30000 });
    const button = page.getByRole("button", { name: ru("runtimes").claim_pause.run.offline, exact: true });
    const reason = page.getByRole("dialog").filter({ has: button }).locator(button);
    await expect(reason).toBeVisible({ timeout: 30000 });
    await page.evaluate(() => document.fonts.ready);

    const row = page.getByRole("dialog").locator("[class*='group/execution-log-row']").filter({ has: button });
    await expect(row).toContainText(child.identifier);
    await expect(row).toContainText("Включает 5 комментариев");
    const count = row.getByText("Включает 5 комментариев", { exact: true });
    const key = row.getByText(child.identifier, { exact: true });
    expect(await key.evaluate((el) => el.scrollWidth - el.clientWidth), "the count gives way before the issue key").toBe(0);
    for (const identifier of [child.identifier, "PLATFORM-12345"]) {
      await row.locator(".font-mono").evaluate((el, text) => { el.textContent = text; }, identifier);
      expect((await reason.boundingBox())!.width, `touch width next to ${identifier}`).toBeGreaterThanOrEqual(48);
      expect(await reason.evaluate((el) => {
        const box = el.getBoundingClientRect();
        return [box.left + 0.5, box.right - 0.5].every((x) => el.contains(document.elementFromPoint(x, box.top + box.height / 2)));
      }), `no edge of the reason is clipped next to ${identifier}`).toBe(true);
      expect(await count.evaluate((el) => el.getBoundingClientRect().width), "the count is gone before anything else shrinks").toBeLessThan(1);
      expect((await row.boundingBox())!.height, "row stays on one line").toBeLessThanOrEqual(32);
      expect(await row.evaluate((el) => el.scrollWidth - el.clientWidth), `row overflow next to ${identifier}`).toBe(0);
    }

    await reason.tap();
    await expect(page.getByText(ru("runtimes").claim_pause.resume.offline)).toBeVisible();
  } finally {
    await context.close();
    await api.cleanup();
    await db.end();
  }
});
