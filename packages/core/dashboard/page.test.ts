// @vitest-environment node
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiClient } from "../api/client";

const stub = (body: unknown) =>
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify(body), { status: 200 })),
  );

describe("getDashboardPage", () => {
  afterEach(() => vi.unstubAllGlobals());
  const client = new ApiClient("https://api.example.test");

  it("keeps a null value as no data", async () => {
    stub({
      source: "root = Column([])",
      surface: null,
      queries: { q: { status: "ok", points: [{ series: "a", at: "2026-01-02", value: null }] } },
    });
    const page = await client.getDashboardPage();
    expect(page.queries.q?.points[0]).toMatchObject({ value: null, updated_at: null });
  });

  it("throws on a malformed response instead of reporting an empty page", async () => {
    stub({ surface: { createSurface: { components: "nope" } } });
    await expect(client.getDashboardPage()).rejects.toThrow(/unreadable/);
  });
});
