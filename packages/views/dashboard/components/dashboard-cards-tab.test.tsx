import { describe, it, expect, afterEach, vi } from "vitest";
import { cleanup, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { DashboardPage } from "@multica/core/api/schemas";
import { renderWithI18n } from "../../test/i18n";
import { DashboardCardsTab } from "./dashboard-cards-tab";

const api = vi.hoisted(() => ({
  getDashboardPage: vi.fn(),
  listPins: vi.fn(async () => []),
  createPin: vi.fn(async () => ({})),
  deletePin: vi.fn(async () => undefined),
}));
vi.mock("@multica/core/api", async (orig) => ({ ...(await orig<object>()), api }));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));
vi.mock("@multica/core/auth", () => ({
  useAuthStore: (select: (s: unknown) => unknown) => select({ user: { id: "user-1" } }),
}));

const card = (id: string, component: string, query: string) => ({
  id,
  component,
  title: `${id} title`,
  query,
});
const point = (series: string, value: number | null, at = "2026-01-02") => ({
  series,
  at,
  value,
  updated_at: new Date(Date.now() - 5 * 60_000).toISOString(),
});

function show(page: DashboardPage | Error) {
  api.getDashboardPage.mockImplementation(async () => {
    if (page instanceof Error) throw page;
    return page;
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderWithI18n(
    <QueryClientProvider client={client}>
      <DashboardCardsTab />
    </QueryClientProvider>,
  );
}

const pageWith = (
  cards: ReturnType<typeof card>[],
  queries: DashboardPage["queries"],
): DashboardPage => ({
  source: "",
  updated_at: null,
  surface: { createSurface: { components: cards } },
  queries,
});

describe("DashboardCardsTab", () => {
  afterEach(cleanup);

  it("shows the latest value of each series with its age", async () => {
    show(
      pageWith([card("cost", "Number", "delivery.usd_per_merged_pr")], {
        "delivery.usd_per_merged_pr": {
          status: "ok",
          points: [point("v1", 9, "2026-01-01"), point("v1", 4.5)],
        },
      }),
    );
    const region = await screen.findByRole("region", { name: "cost title" });
    expect(within(region).getByText("$4.5")).toBeTruthy();
    expect(within(region).queryByText("$9")).toBeNull();
    expect(within(region).getByText("5m ago")).toBeTruthy();
  });

  it("says no data for a null latest value instead of zero or an older value", async () => {
    show(
      pageWith([card("quota", "Number", "sub2api.quota_used_5h")], {
        "sub2api.quota_used_5h": {
          status: "ok",
          points: [point("3", 80, "2026-01-01"), point("3", null)],
        },
      }),
    );
    const region = await screen.findByRole("region", { name: "quota title" });
    expect(within(region).getByText("No data")).toBeTruthy();
    expect(within(region).queryByText(/%/)).toBeNull();
  });

  it.each([
    ["not_connected", "Not connected"],
    ["no_access", "You do not have access to this data"],
    ["unknown_query", "Unknown query"],
  ])("explains a %s query", async (status, text) => {
    show(
      pageWith([card("quota", "Line", "sub2api.quota_pace_7d")], {
        "sub2api.quota_pace_7d": { status, points: [] },
      }),
    );
    expect(await screen.findByText(text)).toBeTruthy();
  });

  it("renders table and status cards, and flags a component it does not know", async () => {
    const pace = { status: "ok", points: [point("3", 1.4)] };
    show(
      pageWith(
        [
          card("table", "Table", "sub2api.quota_pace_7d"),
          card("status", "Status", "sub2api.quota_pace_7d"),
          card("pie", "Pie", "sub2api.quota_pace_7d"),
        ],
        { "sub2api.quota_pace_7d": pace },
      ),
    );
    const table = await screen.findByRole("region", { name: "table title" });
    expect(within(table).getByRole("cell", { name: "1.4×" })).toBeTruthy();
    expect(screen.getByText("Over pace")).toBeTruthy();
    expect(screen.getByText("This app version cannot show this card")).toBeTruthy();
  });

  it("tells an empty page from a failed load", async () => {
    show(new Error("boom"));
    // The query retries before it reports the failure.
    expect(await screen.findByText("Couldn't load the cards", {}, { timeout: 15_000 })).toBeTruthy();
    expect(screen.queryByText("No cards yet")).toBeNull();
    cleanup();
    show({ source: "", surface: null, updated_at: null, queries: {} });
    expect(await screen.findByText("No cards yet")).toBeTruthy();
  }, 20_000);

  it("pins the page as a dashboard item", async () => {
    show({ source: "", surface: null, updated_at: null, queries: {} });
    await userEvent.click(await screen.findByRole("button", { name: "Pin to sidebar" }));
    expect(api.createPin).toHaveBeenCalledWith({ item_type: "dashboard", item_id: "ws-1" });
  });
});
