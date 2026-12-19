import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { ApiError, api } from "@multica/core/api";
import { configStore } from "@multica/core/config";
import { COMPOSIO_MCP_APPS_FLAG } from "@multica/core/feature-flags";
import { I18nProvider } from "@multica/core/i18n/react";
import type { AppRequest, ChatMessage, TimelineEntry } from "@multica/core/types";
import { getTestResources } from "../test/i18n";
import { NavigationProvider, type NavigationAdapter } from "../navigation";
import { ChatAppRequests, IssueAppRequests, IssueThreadAppRequests, renderChatTurnAppRequests } from "./app-requests";

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock("@multica/core/api", () => ({
  ApiError: class ApiError extends Error {
    constructor(message: string, public status: number) {
      super(message);
    }
  },
  api: {
    listAppRequests: vi.fn(), listAppCatalog: vi.fn(), getAppsOverview: vi.fn(), listTimeline: vi.fn(),
    listChatMessagesPage: vi.fn(), approveAppRequest: vi.fn(), rejectAppRequest: vi.fn(), connectApp: vi.fn(),
  },
}));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));
vi.mock("@multica/core/workspace/hooks", () => ({
  useActorName: () => ({ getActorName: (type: string) => (type === "agent" ? "Ops Assistant" : "Dev") }),
}));
vi.mock("@multica/core/auth", () => {
  const state = () => ({ user: { id: "me" } });
  return { useAuthStore: Object.assign((sel: (s: ReturnType<typeof state>) => unknown) => sel(state()), { getState: state }) };
});

const { toast } = await import("sonner");

function req(over: Partial<AppRequest>): AppRequest {
  return {
    id: "req-1", kind: "connect", status: "pending", agent_id: "a1", issue_id: "i1", chat_session_id: null,
    approver_user_id: "me", account_scope: "personal", toolkit_slug: "googlecalendar", tool_slug: "",
    action_class: "read", summary: "I need your calendar to find a slot.", error: null, reason: null,
    redacted: false, adds_app: true, expires_at: "2999-01-01T00:00:00Z", decided_by: null, decided_at: null,
    created_at: "2026-12-19T12:00:00Z", task_id: "t1", source_comment_id: null, ...over,
  };
}

function comment(id: string, over: Partial<TimelineEntry> = {}): TimelineEntry {
  return {
    type: "comment", id, actor_type: "member", actor_id: "me", created_at: "2026-12-19T11:00:00Z",
    parent_id: null, resolved_at: null, ...over,
  } as TimelineEntry;
}

function message(id: string, role: ChatMessage["role"], task: string | null): ChatMessage {
  return { id, chat_session_id: "s1", role, content: "", task_id: task, created_at: "2026-12-19T11:00:00Z" } as ChatMessage;
}

let requests: AppRequest[];

beforeEach(() => {
  configStore.getState().setFeatureFlags({ [COMPOSIO_MCP_APPS_FLAG]: true });
  requests = [];
  vi.mocked(api.listAppRequests).mockImplementation(async () => ({ requests, next_before: null }));
  vi.mocked(api.listAppCatalog).mockResolvedValue({
    catalog_mode: "all", apps: [{ slug: "googlecalendar", name: "Google Calendar", curated: true }],
  });
  vi.mocked(api.getAppsOverview).mockResolvedValue({
    catalog_mode: "all", can_manage: false, team: [], agent_apps: [],
    personal: [{ id: "c1", toolkit_slug: "googlecalendar", status: "active", connected_at: "", last_used_at: null }],
  });
  vi.mocked(api.listTimeline).mockResolvedValue([
    comment("root"), comment("reply", { parent_id: "root" }), comment("done", { resolved_at: "2026-12-19T11:30:00Z" }),
  ]);
  vi.mocked(api.listChatMessagesPage).mockResolvedValue({
    messages: [message("m1", "user", "t1"), message("m2", "assistant", "t1")], has_more: false, next_cursor: null,
  } as never);
  vi.mocked(api.rejectAppRequest).mockResolvedValue(null);
  vi.mocked(api.approveAppRequest).mockResolvedValue(null);
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

function renderWith(node: ReactNode) {
  const navigation: NavigationAdapter = {
    push: vi.fn(), replace: vi.fn(), back: vi.fn(),
    pathname: "/ws/issues/i1", searchParams: new URLSearchParams(), hash: "", getShareableUrl: (p) => p,
  };
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <I18nProvider locale="en" resources={getTestResources()}>
        <NavigationProvider value={navigation}>{node}</NavigationProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
}

const title = "Ops Assistant wants to use Google Calendar";

describe("Issue requests at their source thread", () => {
  it("renders a request on the thread of the comment that started its run, not above the composer", async () => {
    requests = [req({ source_comment_id: "reply" })];
    renderWith(
      <>
        <div data-testid="thread"><IssueThreadAppRequests issueId="i1" rootId="root" /></div>
        <div data-testid="composer"><IssueAppRequests issueId="i1" /></div>
      </>,
    );
    const card = await screen.findByText(title);
    expect(screen.getByTestId("thread")).toContainElement(card);
    await waitFor(() => expect(api.listTimeline).toHaveBeenCalled());
    expect(screen.getAllByText(title)).toHaveLength(1);
  });

  it("keeps the composer fallback without a trusted source or on a resolved thread", async () => {
    requests = [req({ id: "a", source_comment_id: null }), req({ id: "b", source_comment_id: "done" }), req({ id: "c", source_comment_id: "gone" })];
    renderWith(
      <>
        <div data-testid="thread"><IssueThreadAppRequests issueId="i1" rootId="root" /></div>
        <div data-testid="composer"><IssueAppRequests issueId="i1" /></div>
      </>,
    );
    await waitFor(() => expect(screen.getAllByText(title)).toHaveLength(3));
    for (const card of screen.getAllByText(title)) expect(screen.getByTestId("composer")).toContainElement(card);
  });

  it("keeps the decided outcome in place after reload", async () => {
    requests = [req({ status: "approved", adds_app: false, source_comment_id: "root" })];
    renderWith(<IssueThreadAppRequests issueId="i1" rootId="root" />);
    expect(await screen.findByText("Approved")).toBeVisible();
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });
});

describe("Chat requests at the agent turn", () => {
  it("renders on the agent turn of the requesting task and leaves the composer", async () => {
    requests = [req({ issue_id: null, chat_session_id: "s1", task_id: "t1" })];
    renderWith(
      <>
        <div data-testid="turn">{renderChatTurnAppRequests(message("m2", "assistant", "t1"))}</div>
        <div data-testid="composer"><ChatAppRequests sessionId="s1" /></div>
      </>,
    );
    const card = await screen.findByText(title);
    expect(screen.getByTestId("turn")).toContainElement(card);
    await waitFor(() => expect(api.listChatMessagesPage).toHaveBeenCalled());
    expect(screen.getAllByText(title)).toHaveLength(1);
  });

  it("falls back to the composer while the task has no agent turn loaded", async () => {
    requests = [req({ issue_id: null, chat_session_id: "s1", task_id: "t9" })];
    renderWith(<div data-testid="composer"><ChatAppRequests sessionId="s1" /></div>);
    expect(await screen.findByText(title)).toBeVisible();
  });
});

describe("Deciding in place", () => {
  it("declines in one click", async () => {
    requests = [req({ source_comment_id: "root" })];
    const user = userEvent.setup();
    renderWith(<IssueThreadAppRequests issueId="i1" rootId="root" />);
    await user.click(await screen.findByRole("button", { name: "Decline" }));
    await waitFor(() => expect(api.rejectAppRequest).toHaveBeenCalledWith("req-1", undefined));
    expect(api.approveAppRequest).not.toHaveBeenCalled();
  });

  it("sends an optional reason with the same click", async () => {
    requests = [req({ source_comment_id: "root" })];
    const user = userEvent.setup();
    renderWith(<IssueThreadAppRequests issueId="i1" rootId="root" />);
    await user.click(await screen.findByRole("button", { name: "Add a reason" }));
    await user.type(screen.getByPlaceholderText("Reason (optional, the agent sees it)"), "not this week");
    await user.click(screen.getByRole("button", { name: "Decline" }));
    await waitFor(() => expect(api.rejectAppRequest).toHaveBeenCalledWith("req-1", "not this week"));
  });

  it("states what a grant keeps and how to remove it", async () => {
    requests = [req({ source_comment_id: "root" })];
    renderWith(<IssueThreadAppRequests issueId="i1" rootId="root" />);
    expect(await screen.findByText(/Remove it any time from Ops Assistant's apps\./)).toBeVisible();
    expect(await screen.findByRole("button", { name: "Add Google Calendar to Ops Assistant" })).toBeVisible();
  });

  it("shows an expired request without actions before the sweep runs", async () => {
    requests = [req({ source_comment_id: "root", expires_at: "2020-01-01T00:00:00Z" })];
    renderWith(<IssueThreadAppRequests issueId="i1" rootId="root" />);
    expect(await screen.findByText("Expired")).toBeVisible();
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });

  it("says the request expired when the server refuses a late decision", async () => {
    requests = [req({ source_comment_id: "root" })];
    vi.mocked(api.rejectAppRequest).mockRejectedValue(new (ApiError as unknown as new (m: string, s: number) => Error)("request expired", 410));
    const user = userEvent.setup();
    renderWith(<IssueThreadAppRequests issueId="i1" rootId="root" />);
    await user.click(await screen.findByRole("button", { name: "Decline" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Expired"));
  });

  it("never reports success when applying the approval failed", async () => {
    requests = [req({ source_comment_id: "root" })];
    vi.mocked(api.approveAppRequest).mockImplementation(async () => {
      requests = [req({ source_comment_id: "root", status: "failed", adds_app: false, error: "the app could not be added to the agent" })];
      return requests[0]!;
    });
    const user = userEvent.setup();
    renderWith(<IssueThreadAppRequests issueId="i1" rootId="root" />);
    await user.click(await screen.findByRole("button", { name: "Add Google Calendar to Ops Assistant" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalled());
    expect(toast.success).not.toHaveBeenCalled();
    expect(await screen.findByText("Failed")).toBeVisible();
  });
});
