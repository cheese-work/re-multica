import { createHash } from "node:crypto";
import { expect, test } from "@playwright/test";
import { createTestApi, loginAsDefault } from "./helpers";

test("issue comment chips highlight a comment and preview a new attachment by hash", async ({ page, baseURL }) => {
  const apiBase = process.env.NEXT_PUBLIC_API_URL || `http://localhost:${process.env.PORT || "8080"}`;
  const local = (value: string) => ["localhost", "127.0.0.1", "[::1]"].includes(new URL(value).hostname);
  test.skip(!baseURL || !local(baseURL) || !local(apiBase), "Isolated local fixtures only");
  test.setTimeout(120_000);
  await page.setViewportSize({ width: 1440, height: 900 });
  const api = await createTestApi();
  try {
    const slug = await loginAsDefault(page);
    const issue = await api.createIssue("Short references in comments");
    const target = await api.createComment(issue.id, "Open this earlier comment.");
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
    await api.createComment(issue.id, `Comment: ${commentPrefix}. File: \`${filePrefix}\`.\n\nNo match: deadbeef.`);
    const issueURL = `/${slug}/issues/${issue.identifier}`;
    await page.goto(issueURL);
    const commentChip = page.getByRole("link", { name: commentPrefix, exact: true });
    const fileChip = page.getByRole("link", { name: filePrefix, exact: true });
    await expect(commentChip).toHaveAttribute("href", `${issueURL}?comment=${target.id}`);
    await expect(fileChip).toBeVisible();
    const proofDir = process.env.RC1214_SCREENSHOT_DIR;
    if (proofDir) {
      await fileChip.scrollIntoViewIfNeeded();
      await page.screenshot({ path: `${proofDir}/desktop.png` });
    }
    await commentChip.click();
    await expect(page.locator(`#comment-${target.id} [data-comment-highlighted=true], #comment-${target.id}[data-comment-highlighted=true]`)).toBeVisible();
    await fileChip.click();
    await expect(page.getByText("Proof from a newly uploaded file.", { exact: true })).toBeVisible();
    if (proofDir) await page.screenshot({ path: `${proofDir}/attachment-preview.png` });

    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(issueURL);
    await expect(page.getByText(filePrefix, { exact: true })).toBeVisible();
    await expect(fileChip).toHaveCount(0);
    if (proofDir) await page.screenshot({ path: `${proofDir}/mobile.png` });
  } finally {
    await api.cleanup();
  }
});
