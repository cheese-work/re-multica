import { expect, test } from "@playwright/test";
import pg from "pg";
import { createTestApi } from "./helpers";

// Share authentication across the cases; repeated sign-ins hit the API rate limit.
let api: Awaited<ReturnType<typeof createTestApi>>;
test.beforeAll(async () => { api = await createTestApi(); });

for (const scenario of [
  { width: 390, name: "Captain Lead", tier: "balanced" },
  { width: 390, name: "DevPool", tier: "eco" },
  { width: 768, name: "Captain Lead", tier: "balanced" },
  { width: 1024, name: "Captain Lead", tier: "balanced" },
  { width: 1280, name: "Captain Lead", tier: "balanced" },
  { width: 390, name: "Captain Lead", tier: null },
  { width: 768, name: "Captain Lead", tier: null },
  { width: 1024, name: "Captain Lead", tier: null },
  { width: 1280, name: "Captain Lead", tier: null },
  { width: 1440, name: "Captain Lead", tier: "balanced" },
  { width: 1512, name: "Captain Lead", tier: "balanced" },
  { width: 1200, name: "Captain Lead", tier: "balanced" },
  { width: 390, name: "Captain Lead", tier: "balanced", replyName: "Nguyen Hoang Minh Anh Nguyen" },
  { width: 1024, name: "Captain Lead", tier: "balanced", replyName: "Nguyen Hoang Minh Anh Nguyen" },
]) {
  test(`run label stays contained: ${scenario.name}, ${scenario.tier}, ${scenario.width}px${scenario.replyName ? ", long reply name" : ""}`, async ({ page }, testInfo) => {
    const db = new pg.Client(process.env.DATABASE_URL);
    await db.connect();
    let runtimeId: string | undefined;
    try {
      const workspace = (await api.getWorkspaces())[0]!;
      const user = await db.query('SELECT id FROM "user" WHERE email = $1', [api.getEmail()]);
      if (scenario.replyName) {
        await db.query('UPDATE "user" SET name = $1 WHERE id = $2', [scenario.replyName, user.rows[0].id]);
      }
      const runtime = await db.query(
        `INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, owner_id)
         VALUES ($1, 'Layout fixture', 'local', 'claude', 'online', $2) RETURNING id`,
        [workspace.id, user.rows[0].id],
      );
      runtimeId = runtime.rows[0].id;
      const agent = await db.query(
        `INSERT INTO agent (workspace_id, name, runtime_mode, runtime_id, owner_id)
         VALUES ($1, $2, 'local', $3, $4) RETURNING id`,
        [workspace.id, scenario.name, runtimeId, user.rows[0].id],
      );
      const issue = await api.createIssue("Comment run label layout");
      const task = await db.query(
        `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, started_at, completed_at)
         VALUES ($1, $2, $3, 'completed', now() - interval '14 hours', now() - interval '13 hours') RETURNING id`,
        [agent.rows[0].id, runtimeId, issue.id],
      );
      const root = await db.query(
        `INSERT INTO comment (workspace_id, issue_id, author_type, author_id, content, source_task_id, created_at)
         VALUES ($1, $2, 'agent', $3, 'Layout regression fixture.', $4, now() - interval '13 hours') RETURNING id`,
        [workspace.id, issue.id, agent.rows[0].id, task.rows[0].id],
      );
      await db.query(
        `INSERT INTO comment (workspace_id, issue_id, author_type, author_id, content, source_task_id, parent_id, created_at)
         VALUES ($1, $2, $6, $3, 'Reply layout fixture.', $4, $5, now() - interval '12 hours')`,
        [workspace.id, issue.id, scenario.replyName ? user.rows[0].id : agent.rows[0].id, scenario.replyName ? null : task.rows[0].id, root.rows[0].id, scenario.replyName ? "member" : "agent"],
      );
      if (!scenario.replyName) await api.createComment(issue.id, "Human layout fixture.");
      // Only the run metadata is mocked; the root header and its controls are real.
      await page.route(`**/api/issues/${issue.id}/task-runs*`, async (route) => {
        const response = await route.fetch();
        if (!response.ok()) return route.fulfill({ response });
        const tasks = await response.json();
        await route.fulfill({ response, json: tasks.map((run: { id: string }) =>
          run.id === task.rows[0].id
            ? { ...run, preset: scenario.tier ? { tier: scenario.tier, effort: "medium" } : null, usage: [{ provider: "claude", model: "claude-opus-5-6-20261201", input_tokens: 1000, output_tokens: 900, cache_read_tokens: 0, cache_write_tokens: 0 }] }
            : run) });
      });
      await page.addInitScript((token) => {
        localStorage.setItem("multica_token", token!);
      }, api.getToken());
      await page.setViewportSize({ width: scenario.width, height: 900 });
      await page.goto(`/${workspace.slug}/issues/${issue.identifier}`, { waitUntil: "domcontentloaded" });
      const chips = page.getByRole("button", { name: /^Run details:/ });
      const chip = chips.first();
      await expect(chip).toBeVisible({ timeout: 45_000 });
      await page.evaluate(() => document.fonts.ready);
      const geometry = await chip.evaluate((el) => {
        const chipBox = el.getBoundingClientRect();
        let row = el.parentElement!;
        while (!row.querySelector("[data-comment-actions]")) row = row.parentElement!;
        const rowBox = row.getBoundingClientRect();
        const inside = (box: DOMRect, outer: DOMRect) =>
          box.left >= outer.left - 1 && box.right <= outer.right + 1 &&
          box.top >= outer.top - 1 && box.bottom <= outer.bottom + 1;
        const textBoxes = [...el.querySelectorAll("span")]
          .filter((span) => span.getClientRects().length)
          .map((span) => span.getBoundingClientRect());
        const buttons = [...row.querySelectorAll("button")]
          .filter((button) => button.getClientRects().length);
        return {
          rowWidth: rowBox.width,
          chipWidth: chipBox.width,
          textInside: textBoxes.every((box) => inside(box, chipBox)),
          actionsInside: buttons.every((button) => inside(button.getBoundingClientRect(), rowBox)),
          rowOverflow: row.scrollWidth - row.clientWidth,
          pageOverflow: document.documentElement.scrollWidth - innerWidth,
        };
      });
      await page.screenshot({ path: testInfo.outputPath("run-label.png") });
      console.log(`${scenario.width}px / ${scenario.tier ?? "model only"}: ${JSON.stringify(geometry)}`);
      expect(geometry).toMatchObject({ textInside: true, actionsInside: true, rowOverflow: 0, pageOverflow: 0 });
      if (scenario.width === 1512) {
        // The issue pane clears 48rem while the card itself is narrower.
        for (const text of ["Layout regression fixture.", "Reply layout fixture.", "Human layout fixture."]) {
          const body = page.getByText(text, { exact: true });
          await expect(body).toBeVisible();
          const indent = await body.evaluate((el) => {
            const block = el.closest("[data-comment-block]")!;
            return el.getBoundingClientRect().left - block.getBoundingClientRect().left;
          });
          expect(indent, text).toBeGreaterThanOrEqual(47);
        }
      }
      const replyBody = page.getByText("Reply layout fixture.", { exact: true });
      const replyBlock = replyBody.locator("xpath=ancestor::*[@data-comment-block][1]");
      const replyHeader = replyBlock.locator("[data-comment-actions]").locator("..");
      await replyHeader.hover();
      const replyGeometry = await replyHeader.evaluate((header) => {
        const row = header.getBoundingClientRect();
        const buttons = [...header.querySelectorAll("[data-comment-actions] button")];
        return {
          buttons: buttons.length,
          actionsInside: buttons.every((button) => {
            const box = button.getBoundingClientRect();
            return box.left >= row.left && box.right <= row.right + 1 && box.right <= innerWidth;
          }),
          overflow: header.scrollWidth - header.clientWidth,
        };
      });
      await page.screenshot({ path: testInfo.outputPath("reply-actions.png") });
      console.log("Reply actions:", replyGeometry);
      expect(replyGeometry.buttons).toBeGreaterThanOrEqual(2);
      expect(replyGeometry).toMatchObject({ actionsInside: true, overflow: 0 });
      const identity = await replyHeader.evaluate((header) => {
        return [...header.children].filter((child) => child.tagName === "SPAN" && child.matches(".text-body.font-medium, .text-label")).map((child) => {
          const range = document.createRange();
          range.selectNodeContents(child);
          // Ellipsis can produce two rects on the same visual line.
          const lines = new Set([...range.getClientRects()].map((rect) => Math.round(rect.top))).size;
          return { text: child.textContent, lines };
        }).filter((item) => item.text?.trim());
      });
      console.log("Reply identity:", identity);
      expect(identity.length).toBeGreaterThanOrEqual(2);
      for (const item of identity) expect(item.lines, item.text ?? "").toBe(1);
      await chip.click();
      await expect(page.getByText("This run used", { exact: true })).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(page.getByText("This run used", { exact: true })).toBeHidden();
    } finally {
      await page.close();
      await api.cleanup();
      if (runtimeId) {
        await db.query("DELETE FROM agent WHERE runtime_id = $1", [runtimeId]);
        await db.query("DELETE FROM agent_runtime WHERE id = $1", [runtimeId]);
      }
      if (scenario.replyName) {
        await db.query('UPDATE "user" SET name = $1 WHERE email = $2', ["E2E User", api.getEmail()]);
      }
      await db.end();
    }
  });
}
