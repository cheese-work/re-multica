import { createHash } from "node:crypto";
import { expect, test } from "@playwright/test";
import pg from "pg";
import { createTestApi, loginAsDefault } from "./helpers";

test("issue comment chips highlight a comment, open a run, and preview the newest identical upload on web", async ({ page, baseURL }) => {
  const apiBase = process.env.NEXT_PUBLIC_API_URL || `http://localhost:${process.env.PORT || "8080"}`;
  const local = (value: string) => ["localhost", "127.0.0.1", "[::1]"].includes(new URL(value).hostname);
  test.skip(!baseURL || !local(baseURL) || !local(apiBase), "Isolated local fixtures only");
  test.setTimeout(120_000);
  await page.setViewportSize({ width: 1440, height: 900 });
  const timelineQueryErrors: string[] = [];
  page.on("console", (message) => {
    if (message.type() === "error" && message.text().includes("comments-truncated")) {
      timelineQueryErrors.push(message.text());
    }
  });
  const api = await createTestApi();
  const db = new pg.Client(process.env.DATABASE_URL);
  await db.connect();
  let agentId: string | undefined;
  let runtimeId: string | undefined;
  let runId: string | undefined;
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
    const finishedRunId: string = (await db.query(
      `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, started_at, completed_at)
       VALUES ($1, $2, $3, 'completed', now() - interval '1 minute', now()) RETURNING id`,
      [agentId, runtimeId, issue.id],
    )).rows[0].id;
    runId = finishedRunId;
    const runMessage = "Finished preparing the release plan.";
    await db.query(
      "INSERT INTO task_message (task_id, seq, type, content) VALUES ($1, 1, 'text', $2)",
      [finishedRunId, runMessage],
    );
    const runPrefix = finishedRunId.replaceAll("-", "").slice(0, 20);
    const commentPrefix = target.id.replaceAll("-", "").slice(0, 20);
    const notes = "# Release plan\n\nProof from a newly uploaded file.";
    const sha256 = createHash("sha256").update(notes).digest("hex");
    const filePrefix = sha256.slice(0, 8);
    async function uploadAttachment(filename: string) {
      const form = new FormData();
      form.append("file", new Blob([notes], { type: "text/markdown" }), filename);
      form.append("issue_id", issue.id);
      const upload = await fetch(`${apiBase}/api/upload-file`, {
        method: "POST",
        headers: { Authorization: `Bearer ${api.getToken()}`, "X-Workspace-Slug": slug },
        body: form,
      });
      expect(upload.ok).toBe(true);
      const attachment = await upload.json();
      expect(attachment).toMatchObject({ sha256 });
      return attachment.id;
    }
    const olderId = await uploadAttachment("older-plan.md");
    const newestId = await uploadAttachment("release-plan.md");
    expect(newestId).not.toBe(olderId);
    await api.createComment(issue.id, `Comment: ${commentPrefix}. File: \`${filePrefix}\`. Run: ${runPrefix}.\n\nNo match: deadbeef.`);
    const issueURL = `/${slug}/issues/${issue.identifier}`;
    await page.goto(issueURL);
    const commentChip = page.getByRole("link", { name: "E2E User · Open this earlier comment.", exact: true });
    const fileChip = page.getByRole("link", { name: "release-plan.md", exact: true });
    const runChip = page.getByRole("link", { name: "Reference fixture", exact: true });
    await expect(commentChip).toHaveAttribute("href", `${issueURL}#comment-${target.id}`, { timeout: 20_000 });
    await expect(fileChip).toHaveAttribute("href", `/api/attachments/${newestId}/download`);
    await expect(runChip).toHaveAttribute("href", `${issueURL}#comment-${runId}`);
    for (const chip of [commentChip, fileChip, runChip]) {
      await expect(chip).toHaveCSS("display", "inline-flex");
      await expect(chip.locator("svg")).toBeVisible();
    }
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
    await expect(transcript.getByText(runMessage, { exact: true })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(transcript).toBeHidden();
    await fileChip.click();
    await expect(page.getByText("Proof from a newly uploaded file.", { exact: true })).toBeVisible();
    if (proofDir) await page.screenshot({ ...capture, path: `${proofDir}/attachment-preview.png` });

    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(issueURL);
    await expect(commentChip).toBeVisible({ timeout: 20_000 });
    await expect(fileChip).toBeVisible();
    await expect(runChip).toBeVisible();
    await fileChip.scrollIntoViewIfNeeded();
    if (proofDir) await page.screenshot({ ...capture, path: `${proofDir}/mobile.png` });
    await fileChip.click();
    await expect(page.getByText("Proof from a newly uploaded file.", { exact: true })).toBeVisible();
    expect(timelineQueryErrors).toEqual([]);
  } finally {
    if (runId) await db.query("DELETE FROM task_message WHERE task_id = $1", [runId]);
    await api.cleanup();
    if (agentId) await db.query("DELETE FROM agent WHERE id = $1", [agentId]);
    if (runtimeId) await db.query("DELETE FROM agent_runtime WHERE id = $1", [runtimeId]);
    await db.end();
  }
});
