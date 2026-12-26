import { expect, test } from "@playwright/test";
import { createTestApi, loginAsDefault } from "../../../e2e/helpers";

test("drive Issues, Agents and Settings", async ({ page }, info) => {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("console", (message) => { if (message.type() === "error") errors.push(message.text()); });
  page.on("response", (response) => {
    if (new URL(response.url()).pathname.startsWith("/api/") && response.status() >= 400)
      errors.push(`${response.status()} ${new URL(response.url()).pathname}`);
  });
  const api = await createTestApi();
  try {
    const issue = await api.createIssue("Verification sample issue");
    const slug = await loginAsDefault(page);
    await expect(page.getByText(issue.title, { exact: true }).first()).toBeVisible();
    await page.getByText(issue.title, { exact: true }).first().click();
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.identifier}$`));
    await page.screenshot({ path: info.outputPath("issues.png"), animations: "disabled" });
    await page.goto(`/${slug}/agents`);
    await expect(page.getByRole("button", { name: "Search agents", exact: true })).toBeVisible();
    await page.screenshot({ path: info.outputPath("agents.png"), animations: "disabled" });
    await page.goto(`/${slug}/settings`);
    await expect(page.getByRole("link", { name: "General", exact: true })).toBeVisible();
    await page.screenshot({ path: info.outputPath("settings.png"), animations: "disabled" });
    expect(errors, "browser and API errors").toEqual([]);
  } finally {
    try { await api.cleanup(); } finally { await api.deleteWorkspace(); }
  }
});
