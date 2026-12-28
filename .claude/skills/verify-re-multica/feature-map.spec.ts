import { readFileSync } from "node:fs";
import { expect, test } from "@playwright/test";
import { createTestApi, loginAsDefault } from "../../../e2e/helpers";

const features: { page: string; selector: string; seed: string | null; configuration: string }[] =
  JSON.parse(readFileSync(new URL("./features.json", import.meta.url), "utf8"));

for (const feature of features) {
  const screen = feature.page.split("/").at(-2)!;
  test(`feature map: ${screen}`, async ({ page }, info) => {
    test.skip(!!feature.seed, feature.seed ?? "");
    info.annotations.push({ type: "configuration", description: feature.configuration });
    const api = await createTestApi();
    try {
      const slug = await loginAsDefault(page);
      await page.goto(`/${slug}/${screen}`);
      await expect(page).toHaveURL((url) => url.pathname === `/${slug}/${screen}`);
      await expect(page.locator(feature.selector), `${screen}: ${feature.selector}`).toBeVisible();
      await page.screenshot({ path: info.outputPath(`${screen}.png`), animations: "disabled" });
    } finally {
      await page.close();
      try { await api.cleanup(); } finally { await api.deleteWorkspace(); }
    }
  });
}
