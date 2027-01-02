import { expect, test } from "@playwright/test";
import { storefrontMap } from "../packages/views/component-map/fixtures";
import { TestApiClient } from "./fixtures";

let api: TestApiClient;
let slug: string;

test.beforeEach(async ({ page }) => {
  page.on("pageerror", (error) => {
    throw error;
  });
  api = new TestApiClient();
  const suffix = `${Date.now()}-${test.info().workerIndex}`;
  await api.login(`map-${suffix}@multica.ai`, "Alex Morgan");
  const workspace = await api.ensureWorkspace("Product team", `map-${suffix}`);
  slug = workspace.slug;
  await api.markUserOnboarded();
  await page.addInitScript((token) => {
    if (window.top !== window) return;
    localStorage.setItem("multica_token", token!);
    localStorage.setItem("multica:chat:isOpen", "false");
  }, api.getToken());
  await page.setViewportSize({ width: 1440, height: 1000 });
});

test.afterEach(async () => {
  await api?.cleanup();
  await api?.deleteWorkspace();
});

for (const layout of ["TB", "LR"] as const) {
  test(`a colleague's edit preserves focus and zoom on a ${layout} map`, async ({ page }) => {
    const content = storefrontMap(layout);
    const doc = await api.createDoc("Storefront map", content);
    await page.goto(`/${slug}/docs/${doc.id}`);
    const editor = page.locator("[data-doc-mode]");
    await expect(editor).toBeVisible({ timeout: 10_000 });
    test.skip((await editor.getAttribute("data-doc-mode")) === "solo", "This scenario needs live collaboration.");

    const map = page.getByRole("region", { name: "Component map" });
    const cart = map.getByRole("application").locator('[data-map-id="storefront/cart"]');
    const zoom = map.locator('[aria-live="polite"]');
    await expect(cart).toHaveAccessibleName(/Items vanish after sign-in/);
    const initialZoom = await zoom.innerText();
    await map.getByRole("button", { name: "Zoom in" }).click();
    await expect(zoom).not.toHaveText(initialZoom);
    const zoomed = await zoom.innerText();
    await cart.focus();

    const colleague = new TestApiClient();
    const email = `${slug}-colleague@multica.ai`;
    await colleague.login(email, "Robin Miller");
    await api.addMemberByEmail(email);
    colleague.setWorkspaceSlug(slug);
    const revision = (await colleague.getDoc(doc.id)).revision;
    await colleague.updateDoc(doc.id, revision, content.replace("Items vanish after sign-in", "Cart remembers items"));
    await expect(cart).toHaveAccessibleName(/Cart remembers items/);
    await expect(cart).toBeFocused();
    await expect(zoom).toHaveText(zoomed);
  });
}
