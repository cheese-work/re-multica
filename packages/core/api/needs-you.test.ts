import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiClient } from "./client";

const respond = (body: unknown) =>
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } })));

afterEach(() => vi.unstubAllGlobals());

describe("listNeedsYou", () => {
  it("throws on a malformed response instead of reading it as empty", async () => {
    respond({ items: [] });
    await expect(new ApiClient("").listNeedsYou()).rejects.toThrow("Unreadable needs-you response");
  });

  it("reads the gate list", async () => {
    respond([{ kind: "question", id: "c1", issue_id: "i1", identifier: "RC-1", issue_title: "T", summary: "?", stale: false, created_at: "2026-12-25T00:00:00Z" }]);
    await expect(new ApiClient("").listNeedsYou()).resolves.toMatchObject([{ id: "c1", reviewer_lab: null }]);
  });
});
