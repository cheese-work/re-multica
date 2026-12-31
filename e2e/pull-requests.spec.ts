import { expect, test } from "@playwright/test";
import pg from "pg";
import { TestApiClient } from "./fixtures";

test("tracks linked pull requests in the workspace at desktop and mobile widths", async ({ page }, testInfo) => {
  test.setTimeout(120_000);
  const suffix = Date.now().toString(36);
  const api = new TestApiClient();
  await api.login("e2e-prs-" + suffix + "@multica.ai", "PR tester");
  const workspace = await api.ensureWorkspace("PR tracker", "e2e-prs-" + suffix);
  await api.markUserOnboarded();
  const harbor = await api.createProject("Harbor");
  const cedar = await api.createProject("Cedar");
  const db = new pg.Client(process.env.DATABASE_URL);
  await db.connect();
  try {
    const fixtures = [
      { number: 84, title: "Restore webhook delivery", project_id: harbor.id, state: "open", queue: "dequeued", reason: "CI_FAILURE" },
      { number: 91, title: "Keep filters after reload", project_id: cedar.id, state: "open", queue: "queued", reason: null },
      { number: 76, title: "Fix keyboard order", project_id: cedar.id, state: "merged", queue: null, reason: null },
      { number: 75, title: "Retired approach", project_id: cedar.id, state: "closed", queue: null, reason: null },
    ];
    for (const pr of fixtures) {
      const issue = await api.createIssue(pr.title, { project_id: pr.project_id });
      await db.query(
        "WITH pr AS (INSERT INTO github_pull_request (workspace_id, installation_id, repo_owner, repo_name, pr_number, title, state, author_login, html_url, pr_created_at, pr_updated_at, queue_state, dequeue_reason, head_sha, snapshot_head_sha, snapshot_fetched_at, checks_rollup_state, review_decision) " +
          "VALUES ($1, 0, 'example', 'widget', $2, $3, $4, 'fixture-author', 'https://github.com/example/widget/pull/' || $2::int, now(), now(), $5, $6, 'head', 'head', now() - interval '1 hour', 'SUCCESS', 'APPROVED') RETURNING id) " +
          "INSERT INTO issue_pull_request (issue_id, pull_request_id) SELECT $7, id FROM pr",
        [workspace.id, pr.number, pr.title, pr.state, pr.queue, pr.reason, issue.id],
      );
    }

    await page.addInitScript((token) => localStorage.setItem("multica_token", token), api.getToken()!);
    await page.emulateMedia({ colorScheme: "dark", reducedMotion: "reduce" });
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto("/" + workspace.slug + "/issues");
    await page.getByRole("link", { name: "Pull requests", exact: true }).click();
    await expect(page.getByRole("heading", { name: "Pull requests", exact: true })).toBeVisible({ timeout: 45_000 });
    await expect(page.getByRole("list", { name: "Needs attention" })).toContainText("#84");
    await expect(page.getByRole("list", { name: "In progress" })).toContainText("#91");
    await expect(page.getByRole("list", { name: "Merged" })).toContainText("#76");
    await expect(page.getByRole("button", { name: /#75 Retired approach/ })).toHaveCount(0);
    await expect(page.getByText("Showing last known status.")).toBeVisible();
    const avatar = page.getByRole("list", { name: "Needs attention" }).getByTitle("fixture-author");
    await expect(avatar).toBeVisible();
    expect(await avatar.evaluate((el) => getComputedStyle(el, "::after").mixBlendMode)).toBe("normal");
    await page.screenshot({ animations: "disabled", path: testInfo.outputPath("pull-requests-1440.png") });

    await page.getByRole("combobox", { name: "Project" }).selectOption(cedar.id);
    await page.getByRole("button", { name: "Queued", exact: true }).click();
    await expect(page.getByRole("button", { name: /#91 Keep filters/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /#76 Fix keyboard/ })).toHaveCount(0);
    await page.getByRole("button", { name: "All states", exact: true }).click();
    await expect(page.getByRole("button", { name: /#76 Fix keyboard/ })).toBeVisible();

    await page.setViewportSize({ width: 390, height: 844 });
    await page.getByRole("combobox", { name: "Project" }).selectOption("all");
    await page.getByRole("button", { name: "Dequeued", exact: true }).click();
    const trigger = page.getByRole("button", { name: /#84 Restore webhook/ });
    await trigger.click();
    const panel = page.getByRole("dialog");
    await expect(panel.getByText("CI_FAILURE")).toBeVisible();
    await expect(panel.getByRole("link", { name: "Open on GitHub" })).toHaveAttribute("href", "https://github.com/example/widget/pull/84");
    await page.screenshot({ animations: "disabled", path: testInfo.outputPath("pull-requests-panel-390.png") });
    await page.keyboard.press("Escape");
    await expect(panel).toBeHidden();
    await expect(trigger).toBeFocused();
    await page.getByRole("button", { name: "All states", exact: true }).click();
    await expect(page.getByRole("button", { name: /#76 Fix keyboard/ })).toBeVisible();
    await page.screenshot({ animations: "disabled", path: testInfo.outputPath("pull-requests-390.png") });

    const detailRoute = "**/api/issues/pull-requests?details=true";
    await page.route(detailRoute, (route) => route.fulfill({ json: { pull_requests: [] } }));
    await page.reload();
    await expect(page.getByText("No linked pull requests yet")).toBeVisible();
    await expect(page.getByRole("link", { name: "Open issues" })).toBeVisible();
    await page.unroute(detailRoute);

    await page.route(detailRoute, (route) => route.fulfill({
      status: 403,
      json: { error: "forbidden" },
    }));
    await page.reload();
    await expect(page.getByText("You don’t have access to pull requests here")).toBeVisible();
    await expect(page.getByRole("combobox", { name: "Project" })).toHaveCount(0);
  } finally {
    await db.query("DELETE FROM github_pull_request WHERE workspace_id = $1", [workspace.id]);
    await db.end();
    await api.deleteWorkspace();
  }
});
