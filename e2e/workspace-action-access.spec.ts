import { randomUUID } from "node:crypto";
import { expect, test } from "@playwright/test";
import pg from "pg";
import { TestApiClient } from "./fixtures";

test("workspace action visibility and server search at desktop and phone widths", async ({ browser }) => {
  test.setTimeout(120_000);
  const db = new pg.Client(process.env.DATABASE_URL ?? "postgres://multica:multica@localhost:5432/multica?sslmode=disable");
  const owner = new TestApiClient();
  const member = new TestApiClient();
  const id = randomUUID();
  const email = `member-${id}@example.test`;
  const title = "Release readiness checklist";

  await owner.login(`owner-${id}@example.test`, "Workspace Owner");
  const workspace = await owner.ensureWorkspace("Example Workspace", `action-access-${id}`);
  await owner.markUserOnboarded();
  await owner.createIssue(title);
  await member.login(email, "Workspace Member");
  await member.markUserOnboarded();

  await db.connect();
  try {
    await db.query(`INSERT INTO member (workspace_id, user_id, role)
      SELECT $1, id, 'member' FROM "user" WHERE email = $2`, [workspace.id, email]);

    for (const [account, width, canCreate] of [[owner, 1440, true], [member, 390, false]] as const) {
      const page = await browser.newPage({ viewport: { width, height: 900 } });
      try {
        await page.addInitScript((token) => {
          localStorage.setItem("multica_token", token ?? "");
          localStorage.setItem("multica:chat:isOpen", "false");
        }, account.getToken());

        await page.goto(`/${workspace.slug}/agents`);
        const create = page.getByRole("button", { name: "New agent", exact: true }).first();
        if (canCreate) {
          await expect(create).toBeVisible({ timeout: 30_000 });
          await page.screenshot({ path: test.info().outputPath("owner-1440.png") });
          continue;
        }

        await expect(page.getByRole("button", { name: "Display settings" })).toBeVisible({ timeout: 30_000 });
        await expect(create).toHaveCount(0);
        await page.goto(`/${workspace.slug}/agents/new`);
        await expect(page.getByText("Only owners and admins can change this", { exact: true })).toBeVisible();
        await page.screenshot({ path: test.info().outputPath("member-390.png") });

        await page.keyboard.press("ControlOrMeta+k");
        const input = page.getByPlaceholder("Search, or type what needs doing...");
        await expect(input).toBeVisible();
        const serverResult = page.waitForResponse((response) =>
          new URL(response.url()).pathname === "/api/issues/search" && response.ok(),
        );
        await input.fill(title);
        await serverResult;
        await expect(page.getByRole("option", { name: new RegExp(title) }).first()).toBeVisible();
      } finally {
        await page.close();
      }
    }
  } finally {
    await db.end();
    await owner.cleanup();
  }
});
