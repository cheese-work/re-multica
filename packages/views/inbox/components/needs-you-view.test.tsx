import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { I18nProvider } from "@multica/core/i18n/react";
import { RESOURCES } from "../../locales";
import { NeedsYouList } from "./needs-you-view";

const listNeedsYou = vi.hoisted(() => vi.fn());

vi.mock("@multica/core/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/api")>()),
  api: { listNeedsYou },
}));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));
vi.mock("@multica/core/paths", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/paths")>()),
  useWorkspacePaths: () => ({ issueDetail: (ref: string) => `/acme/issues/${ref}` }),
}));
vi.mock("../../navigation", () => ({
  AppLink: ({ href, children }: { href: string; children: React.ReactNode }) => <a href={href}>{children}</a>,
}));

const gate = (over: Record<string, unknown>) => ({
  kind: "review",
  id: "g1",
  issue_id: "i1",
  identifier: "RC-1",
  issue_title: "Build the lens",
  parent_issue_id: "p1",
  parent_identifier: "RC-9",
  parent_title: "Needs you",
  summary: "feat: lens",
  reviewed_sha: "1111111aaaaaaa",
  head_sha: "1111111aaaaaaa",
  stale: false,
  reviewer_lab: "openai",
  evidence_url: "https://github.com/acme/app/pull/1",
  created_at: "2026-12-25T00:00:00Z",
  ...over,
});

function renderList() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <I18nProvider locale="en" resources={RESOURCES}>
        <NeedsYouList />
      </I18nProvider>
    </QueryClientProvider>,
  );
}

describe("NeedsYouList", () => {
  beforeEach(() => {
    listNeedsYou.mockReset();
  });

  it("groups gates under their parent and shows revision, lab and evidence", async () => {
    listNeedsYou.mockResolvedValue([
      gate({}),
      gate({ id: "g2", issue_id: "i2", identifier: "RC-2", stale: true, head_sha: "2222222bbbbbbb" }),
      gate({ kind: "question", id: "c3", issue_id: "i3", identifier: "RC-3", parent_issue_id: null, parent_identifier: null, parent_title: null, summary: "Which colour?", reviewed_sha: null, head_sha: null, reviewer_lab: null, evidence_url: null }),
    ]);
    renderList();

    expect(await screen.findAllByRole("heading")).toHaveLength(2);
    expect(screen.getByRole("heading", { name: /RC-9/ })).toBeVisible();
    expect(screen.getByText("Review passed")).toBeVisible();
    expect(screen.getByText("Review out of date")).toBeVisible();
    expect(screen.getByText("Head is now 2222222")).toBeVisible();
    expect(screen.getAllByText("openai lab")).toHaveLength(2);
    expect(screen.getAllByRole("link", { name: "Evidence" })[0]).toHaveAttribute("href", "https://github.com/acme/app/pull/1");
    expect(screen.getByRole("link", { name: /Which colour/ })).toHaveAttribute("href", "/acme/issues/RC-3#comment-c3");
  });

  it("shows an error with retry, never an empty list, when the response is unreadable", async () => {
    listNeedsYou.mockRejectedValue(new Error("Unreadable needs-you response"));
    renderList();
    expect(await screen.findByRole("button", { name: "Try again" })).toBeVisible();
    expect(screen.queryByText("Nothing needs you")).toBeNull();
  });

  it("says so when no gate is open", async () => {
    listNeedsYou.mockResolvedValue([]);
    renderList();
    expect(await screen.findByText("Nothing needs you")).toBeVisible();
  });
});
