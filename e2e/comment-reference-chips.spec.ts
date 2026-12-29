import { createHash } from "node:crypto";
import { expect, test } from "@playwright/test";
import pg from "pg";
import { createTestApi, loginAsDefault } from "./helpers";

test("issue comment chips highlight a comment, open a run, and preview a new attachment by hash", async ({ page, baseURL }) => {
  const apiBase = process.env.NEXT_PUBLIC_API_URL || `http://localhost:${process.env.PORT || "8080"}`;
  const local = (value: string) => ["localhost", "127.0.0.1", "[::1]"].includes(new URL(value).hostname);
  test.skip(!baseURL || !local(baseURL) || !local(apiBase), "Isolated local fixtures only");
  test.setTimeout(120_000);
  await page.setViewportSize({ width: 1440, height: 900 });
  const api = await createTestApi();
  const db = new pg.Client(process.env.DATABASE_URL);
  await db.connect();
  let agentId: string | undefined;
  let runtimeId: string | undefined;
  try {
    const slug = await loginAsDefault(page);
    const issue = await api.createIssue("Short references in comments");
    const target = await api.createComment(issue.id, "Open this earlier comment.");
    const workspace = (await api.getWorkspaces()).find((entry) => entry.slug === slug)!;
    const owner = (await db.query('SELECT id FROM "user" WHERE email = $1', [api.getEmail()])).rows[0].id;
    runtimeId = (await db.query(
      `INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, owner_id)
       VALUES ($1, 'Reference fixture', 'local', 'claude', 'offline', $2) RETURNING id`,
      [workspace.id, owner],
    )).rows[0].id;
    agentId = (await db.query(
      `INSERT INTO agent (workspace_id, name, runtime_mode, runtime_id, owner_id)
       VALUES ($1, 'Reference fixture', 'local', $2, $3) RETURNING id`,
      [workspace.id, runtimeId, owner],
    )).rows[0].id;
    const runId: string = (await db.query(
      `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, started_at, completed_at)
       VALUES ($1, $2, $3, 'completed', now() - interval '1 minute', now()) RETURNING id`,
      [agentId, runtimeId, issue.id],
    )).rows[0].id;
    const runPrefix = runId.replaceAll("-", "").slice(0, 20);
    const commentPrefix = target.id.replaceAll("-", "").slice(0, 20);
    const notes = "# Release plan\n\nProof from a newly uploaded file.";
    const sha256 = createHash("sha256").update(notes).digest("hex");
    const filePrefix = sha256.slice(0, 8);
    const form = new FormData();
    form.append("file", new Blob([notes], { type: "text/markdown" }), "release-plan.md");
    form.append("issue_id", issue.id);
    const upload = await fetch(`${apiBase}/api/upload-file`, {
      method: "POST",
      headers: { Authorization: `Bearer ${api.getToken()}`, "X-Workspace-Slug": slug },
      body: form,
    });
    expect(upload.ok).toBe(true);
    expect(await upload.json()).toMatchObject({ sha256 });
    await api.createComment(issue.id, `Comment: ${commentPrefix}. File: \`${filePrefix}\`. Run: ${runPrefix}.\n\nNo match: deadbeef.`);
    const issueURL = `/${slug}/issues/${issue.identifier}`;
    await page.goto(issueURL);
    const commentChip = page.getByRole("link", { name: commentPrefix, exact: true });
    const fileChip = page.getByRole("link", { name: filePrefix, exact: true });
    await expect(commentChip).toHaveAttribute("href", `${issueURL}#comment-${target.id}`);
    await expect(fileChip).toBeVisible();
    const runChip = page.getByRole("link", { name: runPrefix, exact: true });
    await expect(runChip).toHaveAttribute("href", `${issueURL}#comment-${runId}`);
    const proofDir = process.env.RC1214_SCREENSHOT_DIR;
    const capture = { style: "nextjs-portal { display: none !important; }" };
    if (proofDir) {
      await fileChip.scrollIntoViewIfNeeded();
      await page.screenshot({ ...capture, path: `${proofDir}/desktop.png` });
    }
    await commentChip.click();
    await expect(page.locator(`#comment-${target.id} [data-comment-highlighted=true], #comment-${target.id}[data-comment-highlighted=true]`)).toBeVisible();
    await runChip.click();
    const transcript = page.getByRole("dialog", { name: "Agent execution transcript" });
    await expect(transcript).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(transcript).toBeHidden();
    await fileChip.click();
    await expect(page.getByText("Proof from a newly uploaded file.", { exact: true })).toBeVisible();
    if (proofDir) await page.screenshot({ ...capture, path: `${proofDir}/attachment-preview.png` });

    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(issueURL);
    await expect(page.getByText(filePrefix, { exact: true })).toBeVisible();
    await expect(fileChip).toHaveCount(0);
    if (proofDir) await page.screenshot({ ...capture, path: `${proofDir}/mobile.png` });
  } finally {
    await api.cleanup();
    if (agentId) await db.query("DELETE FROM agent WHERE id = $1", [agentId]);
    if (runtimeId) await db.query("DELETE FROM agent_runtime WHERE id = $1", [runtimeId]);
    await db.end();
  }
});
