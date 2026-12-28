import { expect, test, type Locator, type Page } from "@playwright/test";

const owner = "44444444-4444-4444-8444-444444444444";
const workspace = { id: "33333333-3333-4333-8333-333333333333", slug: "sandbox-demo", name: "Sandbox demo", role: "owner", created_at: "2026-06-01T00:00:00Z" };

async function mockSandboxReports(page: Page) {
  const now = Date.now();
  const stamped = new Date(now).toISOString();
  const runtimes = [
    { name: "Claude on Maple", daemon_id: "maple", provider: "claude", state: "on" },
    { name: "Codex on Maple", daemon_id: "maple", provider: "codex", state: "off" },
    { name: "Claude on Cedar", daemon_id: "cedar", provider: "claude", state: "on" },
    { name: "Codex on Ash", daemon_id: "ash", provider: "codex" },
    { name: "Codex on Elm", daemon_id: "elm", provider: "codex", state: "off", maintenance: true },
  ].map(({ state, maintenance, ...runtime }, i) => ({
    ...runtime,
    id: `10000000-0000-4000-8000-00000000000${i}`,
    workspace_id: workspace.id,
    owner_id: owner,
    custom_name: runtime.daemon_id.replace(/^./, (first) => first.toUpperCase()),
    runtime_mode: "local",
    status: "online",
    last_seen_at: stamped,
    metadata: state ? { sandbox: { state, observed_at_ms: now, host_maintenance: maintenance === true } } : {},
  }));
  const agentOrders: [string, ...number[]][] = [
    ["Release documentation reviewer with a long name", 0, 1],
    ["Cedar reviewer", 2],
    ["Ash reviewer", 3],
    ["Elm maintainer", 4],
  ];
  const agents = agentOrders.map(([name, runtime, ...backups], i) => ({
    id: `20000000-0000-4000-8000-00000000000${i}`,
    name,
    workspace_id: workspace.id,
    owner_id: owner,
    runtime_id: runtimes[runtime]!.id,
    runtime_mode: "local",
    runtime_config: {},
    runtime_order: { enabled: true, entries: [runtime, ...backups].map((entry) => ({ runtime_id: runtimes[entry]!.id })) },
    visibility: "workspace",
    model: "claude-opus-4",
    status: "idle",
    created_at: stamped,
    updated_at: stamped,
  }));

  await page.addInitScript(() => {
    document.cookie = "multica_logged_in=1; path=/";
    localStorage.setItem("multica_token", "sandbox-demo-token");
    localStorage.setItem("multica:chat:isOpen", "false");
  });
  const responses: Record<string, unknown> = {
    "/api/config": {},
    "/api/me": { id: owner, name: "Quinn Taylor", email: "quinn@example.test", onboarded_at: stamped, language: "en", layout_tour_seen_at: stamped },
    "/api/workspaces": [workspace],
    "/api/runtimes": runtimes,
    "/api/agents": agents,
  };
  await page.route("**/api/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    await route.fulfill({ json: responses[path] ?? [] });
  });
}

async function expectRowsToFit(rows: Locator) {
  for (const row of await rows.all()) {
    const { id, overflow } = await row.evaluate((element) => {
      const { top, bottom } = element.getBoundingClientRect();
      const text = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      const range = document.createRange();
      const overflow: string[] = [];
      for (let node = text.nextNode(); node; node = text.nextNode()) {
        range.selectNodeContents(node);
        if (Array.from(range.getClientRects()).some((rect) => rect.height && (rect.top < top || rect.bottom > bottom))) {
          overflow.push(node.textContent ?? "");
        }
      }
      return { id: element.getAttribute("data-row-id"), overflow };
    });
    expect.soft(overflow, `Text overflowing row ${id}`).toEqual([]);
  }
}

async function expectReadable(label: Locator) {
  await expect(label).toBeVisible();
  const fits = await label.evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const text = range.getBoundingClientRect();
    const row = element.closest("[data-row-id]")!.getBoundingClientRect();
    const cell = element.closest('[role="gridcell"]')!.getBoundingClientRect();
    const clip = element.closest(".truncate")?.getBoundingClientRect() ?? cell;
    return text.top >= row.top && text.bottom <= row.bottom &&
      text.left >= cell.left && text.right <= Math.min(cell.right, clip.right, window.innerWidth);
  });
  expect(fits, `Clipped sandbox reading: ${await label.textContent()}`).toBe(true);
}

for (const width of [390, 1440]) {
  for (const [route, title, warning, on, maintenance] of [
    ["agents", "Release documentation", "Outside sandbox", "In sandbox", "Host maintenance, outside sandbox"],
    ["runtimes", "Maple", "Sandbox off", "Sandbox on", "Maintenance · off"],
  ] as const) {
    test(`${route} sandbox readings fit at ${width}px`, async ({ page }, testInfo) => {
      await page.setViewportSize({ width, height: 850 });
      await mockSandboxReports(page);
      await page.goto(`/${workspace.slug}/${route}`);
      const rows = page.locator("[data-row-id]");
      const mixed = rows.filter({ hasText: title }).filter({ hasText: "Mixed" });
      await expect(mixed).toHaveCount(1, { timeout: 30_000 });
      await expectRowsToFit(rows);
      await expectReadable(mixed.getByText(warning, { exact: true }));
      await expectReadable(mixed.getByText("· Mixed", { exact: true }));
      await expectReadable(rows.getByText(on, { exact: true }));
      await expectReadable(rows.getByText("Sandbox unknown", { exact: true }));
      await expectReadable(rows.getByText(maintenance, { exact: true }));
      await page.screenshot({ path: testInfo.outputPath(`${route}-${width}.png`) });
    });
  }
}
