import { test, expect } from "@playwright/test";
import pg from "pg";
import { TestApiClient } from "./fixtures";

test("agent-only defaults, manual reload and linked reply on desktop and PWA widths", async ({ page }) => {
  test.setTimeout(180000);
  page.setDefaultTimeout(15000);
  const api = new TestApiClient();
  const email = "thread-preview-" + Date.now() + "@example.test";
  await api.login(email, "Sam Reader");
  const workspace = await api.ensureWorkspace("Thread Preview", "thread-preview-" + Date.now());
  await api.markUserOnboarded();
  const issue = await api.createIssue("Review the release checklist");
  const agentRoot = await api.createComment(issue.id, "Automated checks completed successfully.");
  const agentReply = await api.createComment(issue.id, "All three checks passed.", agentRoot.id);
  const humanRoot = await api.createComment(issue.id, "Please verify the checklist before release.");
  await api.createComment(issue.id, "I have reviewed this checklist.", humanRoot.id);
  const db = new pg.Client(process.env.DATABASE_URL);
  await db.connect();
  const { rows: [agent] } = await db.query(
    'INSERT INTO agent (workspace_id, name, runtime_mode, owner_id) SELECT $1, \'Build Agent\', \'local\', id FROM "user" WHERE email = $2 RETURNING id',
    [workspace.id, email],
  );
  await db.query("UPDATE comment SET author_type = 'agent', author_id = $1 WHERE id = ANY($2::uuid[])", [agent.id, [agentRoot.id, agentReply.id, humanRoot.id]]);
  try {
    await page.addInitScript((token) => {
      localStorage.setItem("multica_token", token!);
      localStorage.setItem("multica:chat:isOpen", "false");
    }, api.getToken());
    const url = "/" + workspace.slug + "/issues/" + (issue.identifier ?? issue.id);
    const root = page.locator("#comment-" + agentRoot.id);
    const body = page.locator("#root-comment-body-" + agentRoot.id);
    await page.setViewportSize({ width: 1440, height: 1000 });
    await page.goto(url);
    await expect(root).toBeVisible({ timeout: 30000 });
    await root.hover({ position: { x: 100, y: 20 } });
    await expect(root.getByRole("button", { name: "Expand thread", exact: true })).toBeVisible();
    await expect(body).toBeHidden();
    await expect(page.getByText("I have reviewed this checklist.", { exact: true })).toBeVisible();
    await page.screenshot({ path: (process.env.RC894_PROOF_DIR ?? test.info().outputDir) + "/mixed-1440.png" });
    await page.setViewportSize({ width: 390, height: 1000 });
    await expect(root.getByRole("button", { name: "Expand thread", exact: true })).toBeVisible();
    await page.screenshot({ path: (process.env.RC894_PROOF_DIR ?? test.info().outputDir) + "/mixed-390.png" });
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    await root.hover({ position: { x: 100, y: 20 } });
    await root.getByRole("button", { name: "Expand thread", exact: true }).click();
    await expect(body).toBeVisible();
    await page.reload();
    await expect(body).toBeVisible();
    await root.hover({ position: { x: 100, y: 20 } });
    await root.getByRole("button", { name: "Collapse thread", exact: true }).click();
    await expect(body).toBeHidden();
    await page.goto(url + "#comment-" + agentReply.id);
    await expect(page.getByText("All three checks passed.", { exact: true })).toBeVisible();
  } finally {
    await api.cleanup();
    await db.query("DELETE FROM agent WHERE id = $1", [agent.id]);
    await db.end();
  }
});
