import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { toast } from "sonner";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { api, ApiError } from "@multica/core/api";
import type { AppsOverview, MemberRole, Project } from "@multica/core/types";
import { NavigationProvider, type NavigationAdapter } from "../../navigation";
import { renderWithI18n } from "../../test/i18n";
import { AppDetailPage } from "./app-detail-page";

vi.mock("sonner", () => ({ toast: { error: vi.fn(), success: vi.fn() } }));
vi.mock("@multica/core/api", async (original) => ({ ...(await original<object>()), api: {
  checkGA4Access: vi.fn(), listMembers: vi.fn(),
  getAppsOverview: vi.fn(), listAppCatalog: vi.fn(), listAgents: vi.fn(), updateAgentApps: vi.fn(),
  listProjects: vi.fn(), getConnectorProject: vi.fn(), setConnectorProject: vi.fn(),
  listAppActivity: vi.fn(), getIssue: vi.fn(), requestTeamApp: vi.fn(), dismissTeamAppRequests: vi.fn(),
  connectApp: vi.fn(), getLarkAppDomains: vi.fn(), beginLarkAppAuth: vi.fn(),
} }));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));
vi.mock("@multica/core/paths", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useWorkspacePaths: () => ({
    apps: () => "/acme/apps",
    issueDetail: (id: string) => `/acme/issues/${id}`,
  }),
}));
vi.mock("@multica/core/workspace/hooks", () => ({
  useActorName: () => ({ getActorName: (_type: string, id: string) => `Name ${id}` }),
}));
const viewer = vi.hoisted(() => ({ role: "member" as MemberRole }));
vi.mock("@multica/core/permissions", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/permissions")>()),
  useCurrentMember: () => ({ userId: "me", role: viewer.role, member: null, isLoading: false }),
}));
vi.mock("@multica/core/auth", () => {
  const state = { user: { id: "me" } };
  return { useAuthStore: (selector: (s: typeof state) => unknown) => selector(state) };
});
vi.mock("../../common/use-apps-available", () => ({ useAppsAvailable: () => true }));
vi.mock("../../common/actor-avatar", () => ({ ActorAvatar: () => null }));

let overview: AppsOverview;

beforeEach(() => {
  vi.mocked(api.listMembers).mockResolvedValue([{ can_approve_workspace_config: true, name: "Ada" }] as never);
  viewer.role = "member";
  overview = {
    catalog_mode: "all", can_manage: false, personal: [],
    team: [{ id: "t-notion", toolkit_slug: "notion", status: "active", connected_at: "", last_used_at: null }],
    agent_apps: [
      { agent_id: "mine", toolkit_slug: "gmail", account_scope: "personal", level: "read" },
      { agent_id: "mine", toolkit_slug: "notion", account_scope: "personal", level: "write" },
      { agent_id: "shared", toolkit_slug: "notion", account_scope: "team", level: "write" },
    ],
  };
  vi.mocked(api.getAppsOverview).mockImplementation(async () => overview);
  vi.mocked(api.listAppCatalog).mockResolvedValue({ catalog_mode: "all", apps: [
    { slug: "notion", name: "Notion", category: "Docs", curated: true },
  ] });
  vi.mocked(api.listAgents).mockResolvedValue([
    { id: "mine", name: "Mine", owner_id: "me", archived_at: null },
    { id: "shared", name: "Shared", owner_id: "me", archived_at: null },
    { id: "other", name: "Other", owner_id: "u2", archived_at: null },
    { id: "gone", name: "Gone", owner_id: "me", archived_at: "2026-01-01" },
  ] as never);
  vi.mocked(api.listAppActivity).mockImplementation(async (_slug, scope) => ({
    calls: scope === "personal"
      ? [{ id: "c1", agent_id: "mine", issue_id: "i1", chat_session_id: null, triggered_by: "me",
          tool_slug: "NOTION_CREATE_PAGE", action_class: "write", outcome: "ok", error: null,
          created_at: "2026-11-17T10:00:00Z" }]
      : [{ id: "c2", agent_id: "shared", issue_id: null, chat_session_id: "s1", triggered_by: "u2",
          tool_slug: "NOTION_SEARCH", action_class: "read", outcome: "ok", error: null,
          created_at: "2026-11-17T11:00:00Z" }],
  }) as never);
  vi.mocked(api.getIssue).mockResolvedValue({ id: "i1", identifier: "MUL-7" } as never);
  vi.mocked(api.updateAgentApps).mockImplementation(async (agentId, body) => {
    overview = {
      ...overview,
      agent_apps: [
        ...overview.agent_apps.filter((a) => a.agent_id !== agentId),
        ...body.apps.map((a) => ({ agent_id: agentId, toolkit_slug: a.toolkit_slug, account_scope: a.account_scope, level: a.level ?? "write" })),
      ],
    };
    return { apps: overview.agent_apps.filter((a) => a.agent_id === agentId) };
  });
});
afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

function renderPage(slug = "notion", searchParams = new URLSearchParams()) {
  const adapter: NavigationAdapter = {
    push: vi.fn(), replace: vi.fn(), back: vi.fn(), pathname: `/acme/apps/${slug}`,
    searchParams, hash: "", getShareableUrl: (p) => p,
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return renderWithI18n(
    <QueryClientProvider client={client}>
      <NavigationProvider value={adapter}>
        <AppDetailPage toolkitSlug={slug} />
      </NavigationProvider>
    </QueryClientProvider>,
  );
}

const agentSwitch = (agent: string) => screen.getByRole("switch", { name: `Let ${agent} use Notion` });

describe("AppDetailPage", () => {
  it("links and unlinks a connector from an active project after each successful write", async () => {
    viewer.role = "admin";
    overview.can_manage = true;
    vi.mocked(api.listAppCatalog).mockResolvedValue({ catalog_mode: "all", apps: [
      { slug: "sub2api", name: "Sub2API", curated: true, team_only: true, project_linkable: true },
    ] });
    const projects = [
      { id: "project-1", title: "Usage", archived_at: null },
      { id: "archived", title: "Archived", archived_at: "2026-01-01T00:00:00Z" },
    ] as Project[];
    vi.mocked(api.listProjects).mockResolvedValue({ projects, total: projects.length });
    let linked: string | null = null;
    vi.mocked(api.getConnectorProject).mockImplementation(async () => ({ project_id: linked }));
    vi.mocked(api.setConnectorProject).mockImplementation(async (_workspace, _slug, project, shouldLink) => {
      linked = shouldLink ? project : null;
    });

    const user = userEvent.setup();
    renderPage("sub2api");

    const picker = await screen.findByRole("combobox", { name: "Project" });
    const link = screen.getByRole("button", { name: "Link project" });
    expect(link).toBeDisabled();
    await user.click(picker);
    const option = await screen.findByRole("option", { name: "Usage" });
    expect(screen.queryByRole("option", { name: "Archived" })).not.toBeInTheDocument();
    await user.click(option);
    await user.click(link);
    expect(api.setConnectorProject).toHaveBeenNthCalledWith(1, "ws-1", "sub2api", "project-1", true);
    const unlink = await screen.findByRole("button", { name: "Unlink project" });
    expect(screen.getByText("Usage")).toBeVisible();

    await user.click(unlink);
    expect(api.setConnectorProject).toHaveBeenNthCalledWith(2, "ws-1", "sub2api", "project-1", false);
    expect(await screen.findByRole("button", { name: "Link project" })).toBeDisabled();
  });

  it("shows the last connector read and a read-only Connect dialog without server-key copy", async () => {
    const user = userEvent.setup();
    const lastRead = "2026-12-29T04:01:00Z";
    viewer.role = "admin";
    overview.can_manage = true;
    overview.team = [{
      id: "t-sub2api", toolkit_slug: "sub2api", status: "active", connected_at: "", last_used_at: null,
      last_successful_read_at: lastRead,
    }];
    vi.mocked(api.listAppCatalog).mockResolvedValue({ catalog_mode: "all", apps: [
      { slug: "sub2api", name: "Sub2API", curated: true, team_only: true, server_configured: true },
    ] });
    const page = renderPage("sub2api");
    const serverKeyCopy = /key is configured on the server/i;

    const lastReadLabel = await screen.findByText(/last successful read/i);
    expect(lastReadLabel.querySelector("time")).toHaveAttribute("datetime", lastRead);
    expect(screen.queryByText(serverKeyCopy)).not.toBeInTheDocument();

    overview.team = [];
    page.unmount();
    renderPage("sub2api");
    await user.click(await screen.findByRole("button", { name: "Connect" }));
    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByText("Search, list and fetch", { exact: false })).toBeVisible();
    expect(dialog.queryByText("Create and update content", { exact: false })).not.toBeInTheDocument();
    expect(dialog.queryByText(serverKeyCopy)).not.toBeInTheDocument();
  });

  it.each([
    ["connector_key_rejected", "The service rejected the key."],
    ["connector_read_failed", "The app could not complete a read. Try connecting again."],
  ])("shows the safe message for connector callback %s", async (reason, message) => {
    renderPage("sub2api", new URLSearchParams({ app_connect_error: "sub2api", app_connect_error_reason: reason }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(message));
    expect(toast.error).toHaveBeenCalledTimes(1);
  });

  it("offers only the team account on the Apify page", async () => {
    viewer.role = "admin";
    overview.can_manage = true;
    vi.mocked(api.listAppCatalog).mockResolvedValue({ catalog_mode: "all", apps: [
      { slug: "apify", name: "Apify", curated: true, recommended_scope: "team", team_only: true },
    ] });

    renderPage("apify");

    await screen.findByRole("heading", { name: "Apify" });
    const team = document.querySelector('[data-account-row="team:apify"]') as HTMLElement;
    expect(within(team).getByRole("button", { name: "Connect" })).toBeVisible();
    expect(document.querySelector('[data-account-row="personal:apify"]')).not.toBeInTheDocument();
  });

  it("keeps personal Connect available when the catalog fails for a regular app", async () => {
    overview.team_only_toolkits = [];
    vi.mocked(api.listAppCatalog).mockRejectedValue(new Error("catalog unavailable"));
    renderPage();

    expect(await screen.findByRole("button", { name: "Connect" })).toBeVisible();
    const personal = document.querySelector('[data-account-row="personal:notion"]') as HTMLElement;
    expect(within(personal).getByRole("button", { name: "Connect" })).toBeVisible();
  });

  it("uses the overview's team-only metadata when the catalog fails", async () => {
    viewer.role = "admin";
    overview.can_manage = true;
    overview.team_only_toolkits = ["apify"];
    vi.mocked(api.listAppCatalog).mockRejectedValue(new Error("catalog unavailable"));
    renderPage("apify");

    expect(await screen.findByRole("button", { name: "Connect" })).toBeVisible();
    expect(document.querySelector('[data-account-row="personal:apify"]')).not.toBeInTheDocument();
  });

  it("keeps domain management with the connected account actions and opens the saved app", async () => {
    const user = userEvent.setup();
    const metadata = { brand: "lark", account_name: "Alex", app_id: "cli_demo", granted_domains: ["docs", "wiki"] };
    overview.personal = [{ id: "p1", toolkit_slug: "feishu", status: "active", connected_at: "", last_used_at: null, metadata }];
    overview.agent_apps = [{ agent_id: "mine", toolkit_slug: "feishu", account_scope: "personal", level: "write" }];
    vi.mocked(api.listAppCatalog).mockResolvedValue({ catalog_mode: "all", apps: [
      { slug: "feishu", name: "Feishu / Lark", curated: true, provider: "multica_cli" },
    ] });
    vi.mocked(api.getLarkAppDomains).mockResolvedValue({ domains: [], existing_app: { ...metadata, status: "active" } });
    vi.mocked(api.beginLarkAppAuth).mockResolvedValue({
      ...metadata, session_token: "test", verification_url: "https://example.com/verify",
      user_code: "CODE", expires_in: 240, interval: 5, scopes: [], domains: metadata.granted_domains,
    });
    renderPage("feishu");
    const manage = await screen.findByRole("button", { name: "Manage domains" });
    expect(manage.parentElement).toContainElement(screen.getByRole("button", { name: "Feishu / Lark actions" }));
    expect(screen.getByText("Lark (Global)").parentElement).toHaveTextContent("Alex");
    expect(screen.getByText(/2 domains authorized/)).toHaveTextContent("Used only in runs you start");
    expect(await screen.findByText("Whoever starts the run")).toBeVisible();
    expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
    await user.click(manage);
    expect(await screen.findByRole("link", { name: /Open confirmation/ })).toHaveAttribute("href", "https://example.com/verify");
    expect(api.beginLarkAppAuth).toHaveBeenCalledWith("personal", expect.objectContaining({ domains: ["docs", "wiki"] }));
  });

  it("offers reconnection instead of managing expired Feishu grants", async () => {
    overview.personal = [{ id: "p1", toolkit_slug: "feishu", status: "expired", connected_at: "", last_used_at: null }];
    vi.mocked(api.listAppCatalog).mockResolvedValue({ catalog_mode: "all", apps: [
      { slug: "feishu", name: "Feishu / Lark", curated: true, provider: "multica_cli" },
    ] });
    renderPage("feishu");
    expect(await screen.findByRole("button", { name: "Reconnect" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "Manage domains" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Ask an admin" })).not.toBeInTheDocument();
  });

  it("lists live agents with whose account each uses", async () => {
    renderPage();
    await waitFor(() => expect(agentSwitch("Mine")).toBeChecked());
    expect(agentSwitch("Shared")).toBeChecked();
    expect(agentSwitch("Other")).not.toBeChecked();
    expect(screen.queryByText("Gone")).not.toBeInTheDocument();
    expect(screen.getByText("Not using Notion")).toBeInTheDocument();
  });

  it("saves an agent's whole app list when it stops using the app", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(agentSwitch("Mine")).not.toHaveAttribute("aria-disabled", "true"));
    await user.click(agentSwitch("Mine"));
    await waitFor(() => expect(api.updateAgentApps).toHaveBeenCalledWith("mine", {
      apps: [{ toolkit_slug: "gmail", account_scope: "personal", level: "read" }],
    }));
    await waitFor(() => expect(agentSwitch("Mine")).not.toBeChecked());
  });

  it("shows the new value before the save lands and keeps it after", async () => {
    let finish!: () => void;
    const saved = new Promise<void>((resolve) => { finish = resolve; });
    const save = vi.mocked(api.updateAgentApps).getMockImplementation()!;
    vi.mocked(api.updateAgentApps).mockImplementation(async (agentId, body) => {
      await saved;
      return save(agentId, body);
    });
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(agentSwitch("Mine")).not.toHaveAttribute("aria-disabled", "true"));
    await user.click(agentSwitch("Mine"));
    expect(agentSwitch("Mine")).not.toBeChecked();
    expect(agentSwitch("Mine")).toHaveAttribute("aria-disabled", "true");
    finish();
    await waitFor(() => expect(agentSwitch("Mine")).not.toHaveAttribute("aria-disabled", "true"));
    expect(agentSwitch("Mine")).not.toBeChecked();
  });

  it("puts the switch back when the save fails", async () => {
    vi.mocked(api.updateAgentApps).mockRejectedValue(new Error("nope"));
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(agentSwitch("Mine")).not.toHaveAttribute("aria-disabled", "true"));
    await user.click(agentSwitch("Mine"));
    await waitFor(() => expect(agentSwitch("Mine")).not.toHaveAttribute("aria-disabled", "true"));
    expect(agentSwitch("Mine")).toBeChecked();
  });

  it("gives a member's agent the triggerer's account when enabled", async () => {
    overview.agent_apps = overview.agent_apps.filter((a) => a.agent_id !== "mine" || a.toolkit_slug !== "notion");
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(agentSwitch("Mine")).not.toHaveAttribute("aria-disabled", "true"));
    await user.click(agentSwitch("Mine"));
    await waitFor(() => expect(api.updateAgentApps).toHaveBeenCalledWith("mine", {
      apps: [
        { toolkit_slug: "gmail", account_scope: "personal", level: "read" },
        { toolkit_slug: "notion", account_scope: "personal", level: "write" },
      ],
    }));
  });

  it("keeps members off team-account agents and agents they can't edit", async () => {
    renderPage();
    await waitFor(() => expect(agentSwitch("Mine")).not.toHaveAttribute("aria-disabled", "true"));
    expect(agentSwitch("Shared")).toHaveAttribute("aria-disabled", "true");
    expect(agentSwitch("Other")).toHaveAttribute("aria-disabled", "true");
  });

  it("lets an admin change any agent", async () => {
    viewer.role = "admin";
    overview.can_manage = true;
    renderPage();
    await waitFor(() => expect(agentSwitch("Shared")).not.toHaveAttribute("aria-disabled", "true"));
    expect(agentSwitch("Other")).not.toHaveAttribute("aria-disabled", "true");
  });

  it("shows members only their own activity, and admins the team's too", async () => {
    const first = renderPage();
    expect(await screen.findByText("Create page")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("link", { name: "MUL-7" })).toHaveAttribute("href", "/acme/issues/MUL-7"));
    expect(screen.queryByText("Search")).not.toBeInTheDocument();
    expect(api.listAppActivity).toHaveBeenCalledTimes(1);
    first.unmount();

    overview.can_manage = true;
    renderPage();
    expect(await screen.findByText("Search")).toBeInTheDocument();
    const rows = screen.getAllByText(/^(Search|Create page)$/).map((el) => el.textContent);
    expect(rows).toEqual(["Search", "Create page"]);
  });

  it("offers a member to ask for a team account the workspace lacks", async () => {
    overview.team = [];
    vi.mocked(api.requestTeamApp).mockResolvedValue(undefined as never);
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("button", { name: "Ask an admin" }));
    await waitFor(() => expect(api.requestTeamApp).toHaveBeenCalledWith("notion", undefined));
  });

  it("shows admins who asked for the team account and lets them decline it", async () => {
    overview = {
      ...overview, can_manage: true, team: [],
      team_requests: [{ toolkit_slug: "notion", requested_by: ["u2", "u3"], agent_ids: [], last_requested_at: "" }],
    };
    vi.mocked(api.dismissTeamAppRequests).mockResolvedValue(undefined as never);
    const user = userEvent.setup();
    renderPage();
    await screen.findAllByText("Requested · Name u2, Name u3");
    const team = document.querySelector('[data-account-row="team:notion"]') as HTMLElement;
    expect(within(team).getByRole("button", { name: "Connect" })).toBeInTheDocument();
    await user.click(within(team).getByRole("button", { name: "Decline" }));
    await waitFor(() => expect(api.dismissTeamAppRequests).toHaveBeenCalledWith("notion"));
  });
});

describe("Google Analytics setup", () => {
  const property = { property: "properties/1", display_name: "Storefront" };
  const configured = () => {
    overview.can_connect_team_apps = true;
    overview.ga4_viewer_email = "viewer@example.test";
  };
  it.each([
    { partial: false, properties: [], message: /no readable properties/i },
    { partial: false, properties: [property], message: /viewer access verified/i },
    { partial: true, properties: [property], message: /some properties verified/i },
  ])("reports discovery result $message", async ({ partial, properties, message }) => {
    configured();
    vi.mocked(api.checkGA4Access).mockResolvedValue({ partial, properties });
    renderPage("ga4");
    await userEvent.click(await screen.findByRole("button", { name: "Check access" }));
    expect(await screen.findByText(message)).toBeVisible();
    expect(screen.queryAllByText("Not placed yet")).toHaveLength(properties.length);
    expect(api.getConnectorProject).not.toHaveBeenCalled();
    expect(api.listAppActivity).not.toHaveBeenCalled();
  });
  it.each([
    [new ApiError("forbidden", 403, ""), /ask a workspace owner/i],
    [new ApiError("denied", 502, "", { code: "ga4_viewer_denied" }), /rejected access/i],
    [new ApiError("failed", 502, ""), /could not check access/i],
    [new ApiError("unavailable", 404, ""), /unavailable on this server/i],
  ] as const)("explains %s", async (error, message) => {
    configured();
    vi.mocked(api.checkGA4Access).mockRejectedValue(error);
    renderPage("ga4");
    await userEvent.click(await screen.findByRole("button", { name: "Check access" }));
    expect(await screen.findByText(message)).toBeVisible();
  });
  it("names the owner when the member lacks the right", async () => {
    renderPage("ga4");
    expect(await screen.findByText(/ask a workspace owner.*Ada/i)).toBeVisible();
    expect(screen.queryByRole("button", { name: "Check access" })).not.toBeInTheDocument();
  });
  it("offers no check on an unconfigured server", async () => {
    overview.can_connect_team_apps = true;
    renderPage("ga4");
    expect(await screen.findByText(/unavailable on this server/i)).toBeVisible();
    expect(screen.queryByRole("button", { name: "Check access" })).not.toBeInTheDocument();
  });
  it("does not call GA4 offline", async () => {
    configured();
    renderPage("ga4");
    const check = await screen.findByRole("button", { name: "Check access" });
    const online = vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
    try {
      act(() => window.dispatchEvent(new Event("offline")));
      await userEvent.click(check);
      expect(await screen.findByRole("alert")).toHaveTextContent(/offline/i);
      expect(check).toBeEnabled();
      expect(api.checkGA4Access).not.toHaveBeenCalled();
    } finally {
      online.mockRestore();
      act(() => window.dispatchEvent(new Event("online")));
    }
  });
});
