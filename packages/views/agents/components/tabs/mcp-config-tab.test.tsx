// @vitest-environment jsdom

import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { ApiError } from "@multica/core/api";
import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "../../../locales/en/common.json";
import enAgents from "../../../locales/en/agents.json";
import { McpConfigTab } from "./mcp-config-tab";

const TEST_RESOURCES = { en: { common: enCommon, agents: enAgents } };

const mockRuntimeCapabilities = vi.hoisted(() => vi.fn());
const mockAddServer = vi.hoisted(() => vi.fn());
const mockSetEnabled = vi.hoisted(() => vi.fn());
const mockRemoveServer = vi.hoisted(() => vi.fn());

const workspaceMcp = vi.hoisted(() => ({
  // Servers ASSIGNED to this agent, and the workspace library to pick from.
  assigned: [] as Array<Record<string, unknown>>,
  library: [] as Array<Record<string, unknown>>,
}));

// The workspace section reads the agent's assignments plus the library.
// Stubbing the query options keeps this a pure render test — the real ones
// would hit fetch.
vi.mock("@multica/core/workspace/queries", () => ({
  agentMcpServersOptions: (agentId: string) => ({
    queryKey: ["agents", agentId, "mcp-servers"],
    queryFn: () => Promise.resolve(workspaceMcp.assigned),
    enabled: agentId !== "",
  }),
  workspaceMcpServersOptions: (wsId: string) => ({
    queryKey: ["workspaces", wsId, "mcp-servers"],
    queryFn: () => Promise.resolve(workspaceMcp.library),
    enabled: wsId !== "",
  }),
}));

vi.mock("@multica/core/workspace/mutations", () => ({
  useAddAgentMcpServer: () => ({ mutateAsync: mockAddServer, isPending: false }),
  useSetAgentMcpServerEnabled: () => ({ mutateAsync: mockSetEnabled, isPending: false }),
  useRemoveAgentMcpServer: () => ({ mutateAsync: mockRemoveServer, isPending: false }),
}));

const wsServer = (over: Record<string, unknown>) => ({
  id: "srv-1",
  workspace_id: "ws-1",
  name: "shared-linear",
  transport: "http",
  created_at: "2026-08-14T00:00:00Z",
  updated_at: "2026-08-14T00:00:00Z",
  ...over,
});

// The tab reads discovery through runtimeCapabilitiesOptions; existing tests
// render with runtime={null} so the query stays disabled and never fires.
vi.mock("@multica/core/runtimes", async () => {
  const actual =
    await vi.importActual<typeof import("@multica/core/runtimes")>(
      "@multica/core/runtimes",
    );
  return {
    ...actual,
    runtimeCapabilitiesOptions: (runtimeId: string | null) => ({
      queryKey: ["runtime-capabilities", runtimeId],
      queryFn: () => mockRuntimeCapabilities(runtimeId),
      enabled: Boolean(runtimeId),
      retry: false,
    }),
  };
});

vi.mock("sonner", () => ({
  toast: {
    error: vi.fn(),
    success: vi.fn(),
  },
}));

const baseAgent: Agent = {
  id: "agent-1",
  workspace_id: "ws-1",
  runtime_id: "runtime-1",
  name: "Agent",
  description: "",
  avatar_url: null,
  runtime_mode: "local",
  runtime_config: {},
  custom_args: [],
  visibility: "workspace",
  permission_mode: "public_to",
  invocation_targets: [{ target_type: "workspace", target_id: null }],
  status: "idle",
  max_concurrent_tasks: 1,
  model: "",
  owner_id: "user-1",
  skills: [],
  created_at: "2026-05-28T00:00:00Z",
  updated_at: "2026-05-28T00:00:00Z",
  archived_at: null,
  archived_by: null,
};

function TestShell({ children }: { children: React.ReactNode }) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return (
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    </I18nProvider>
  );
}

function renderTab(
  overrides: Partial<Agent> = {},
  runtime: AgentRuntime | null = null,
  currentUserId: string | null = "user-1",
) {
  return render(
    <TestShell>
      <McpConfigTab
        agent={{ ...baseAgent, ...overrides }}
        runtime={runtime}
        currentUserId={currentUserId}
      />
    </TestShell>,
  );
}

const onlineRuntime: AgentRuntime = {
  id: "runtime-1",
  workspace_id: "ws-1",
  daemon_id: "daemon-1",
  name: "Claude (Mac)",
  runtime_mode: "local",
  provider: "claude",
  launch_header: "",
  status: "online",
  device_info: "Mac",
  metadata: {},
  owner_id: "user-1",
  visibility: "private",
  last_seen_at: null,
  created_at: "2026-07-11T00:00:00Z",
  updated_at: "2026-07-11T00:00:00Z",
};

describe("McpConfigTab", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    workspaceMcp.assigned = [];
    workspaceMcp.library = [];
    mockAddServer.mockResolvedValue([]);
    mockSetEnabled.mockResolvedValue([]);
    mockRemoveServer.mockResolvedValue([]);
  });

  it("renders redacted managed MCP without exposing add or edit controls", () => {
    renderTab({ mcp_config: null, mcp_config_redacted: true });

    expect(screen.getByText(/hidden from your view/i)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /add mcp/i })).not.toBeInTheDocument();
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
  });

  it("projects historical aggregate config into individually managed rows", () => {
    renderTab({
      mcp_config: {
        version: 1,
        mcpServers: {
          fetch: { command: "uvx", args: ["mcp-server-fetch"] },
          docs: { type: "http", url: "https://example.test/mcp", enabled: false },
        },
      },
    });

    expect(screen.getByText("fetch")).toBeInTheDocument();
    expect(screen.getByText("docs")).toBeInTheDocument();
    expect(
      within(screen.getByText("docs").closest("li")!).getByText("Off for agent"),
    ).toBeVisible();
    expect(screen.getByLabelText("STDIO")).toBeInTheDocument();
    expect(screen.getByLabelText("Streamable HTTP")).toBeInTheDocument();
    expect(screen.getByText("STDIO")).toBeVisible();
    expect(screen.getByText("Streamable HTTP")).toBeVisible();
    expect(screen.getByRole("heading", { name: /legacy mcp servers/i })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /inherited from runtime/i })).toBeInTheDocument();
    expect(screen.getByText(/to use these servers in runs/i)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /add mcp|rename server|edit configuration|delete mcp/i })).toBeNull();
  });

  it("lists inherited MCP servers discovered from the assigned runtime", async () => {
    mockRuntimeCapabilities.mockResolvedValue({
      skills: [],
      supported: true,
      mcpServers: [
        { name: "linear", transport: "http", source: "User config", enabled: true },
      ],
      mcpSupported: true,
    });

    renderTab({}, onlineRuntime);

    const row = (await screen.findByText("linear")).closest("li")!;
    expect(within(row).getByText("Streamable HTTP")).toBeVisible();
  });

  it("shows a permission notice when capability discovery is forbidden", async () => {
    mockRuntimeCapabilities.mockRejectedValue(
      new ApiError("insufficient permissions", 403, "Forbidden"),
    );

    renderTab({}, onlineRuntime);

    expect(
      await screen.findByText(
        "You don't have permission to view this runtime's MCP servers.",
      ),
    ).toBeInTheDocument();
  });

  it("does not discover MCP servers for another member's private runtime", async () => {
    renderTab({}, { ...onlineRuntime, owner_id: "user-2" }, "admin-1");

    expect(
      await screen.findByText(
        "You don't have permission to view this runtime's MCP servers.",
      ),
    ).toBeInTheDocument();
    expect(mockRuntimeCapabilities).not.toHaveBeenCalled();
  });

  it("shows a retry notice when capability discovery fails", async () => {
    mockRuntimeCapabilities.mockRejectedValue(
      new Error("daemon did not respond within 3 minutes"),
    );

    renderTab({}, onlineRuntime);

    expect(
      await screen.findByText(
        "Couldn't discover runtime MCP servers. Try again.",
      ),
    ).toBeInTheDocument();
  });
});

// The workspace layer (GH #6062) reaches an agent only when someone assigns
// it, so the tab has to show what is assigned, let an owner assign more, and
// never imply an unassigned library entry is in play.
describe("McpConfigTab workspace servers", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    workspaceMcp.assigned = [];
    workspaceMcp.library = [];
    mockAddServer.mockResolvedValue([]);
    mockSetEnabled.mockResolvedValue([]);
    mockRemoveServer.mockResolvedValue([]);
  });

  it("lists the workspace servers assigned to this agent", async () => {
    workspaceMcp.assigned = [wsServer({ enabled: true })];
    renderTab({ mcp_config: null });

    const row = (await screen.findByText("shared-linear")).closest("li")!;
    expect(within(row).getByText("Streamable HTTP")).toBeVisible();
    expect(screen.getByText(/From the workspace library/)).toBeInTheDocument();
  });

  // The defining property of this model: a library entry nobody assigned must
  // not appear as if the agent had it.
  it("does not show unassigned library servers as the agent's", async () => {
    workspaceMcp.library = [wsServer({ name: "not-assigned" })];
    renderTab({ mcp_config: null });

    expect(
      await screen.findByText(/No workspace MCP servers assigned/),
    ).toBeInTheDocument();
    expect(screen.queryByText("not-assigned")).toBeNull();
  });

  it("assigns a library server through the picker", async () => {
    const user = userEvent.setup();
    workspaceMcp.library = [wsServer({ id: "srv-9", name: "pickable" })];
    renderTab({ mcp_config: null });

    await user.click(await screen.findByRole("button", { name: /Add from workspace/ }));
    const option = await screen.findByRole("menuitem", { name: /pickable/ });
    expect(within(option).getByText("Streamable HTTP")).toBeVisible();
    await user.click(option);

    await waitFor(() => expect(mockAddServer).toHaveBeenCalledWith("srv-9"));
  });

  it("toggles an assignment off without dropping it", async () => {
    const user = userEvent.setup();
    workspaceMcp.assigned = [wsServer({ enabled: true })];
    renderTab({ mcp_config: null });

    await user.click(
      await screen.findByRole("switch", { name: /Enable shared-linear/i }),
    );

    await waitFor(() =>
      expect(mockSetEnabled).toHaveBeenCalledWith({ serverId: "srv-1", enabled: false }),
    );
    expect(mockRemoveServer).not.toHaveBeenCalled();
  });

  it("removes an assignment", async () => {
    const user = userEvent.setup();
    workspaceMcp.assigned = [wsServer({ enabled: true })];
    renderTab({ mcp_config: null });

    await user.click(
      await screen.findByRole("button", { name: /Remove shared-linear/i }),
    );

    await waitFor(() => expect(mockRemoveServer).toHaveBeenCalledWith("srv-1"));
  });

  it("keeps a same-named workspace assignment enabled", async () => {
    workspaceMcp.assigned = [wsServer({ name: "linear", enabled: true })];
    renderTab({
      mcp_config: { mcpServers: { linear: { url: "https://agent.example" } } },
    });

    expect(await screen.findByRole("switch", { name: /enable linear/i })).toBeChecked();
    expect(screen.queryByText("Overridden")).toBeNull();
  });

  // A member without edit rights can still read what the agent runs with —
  // the inventory carries no credential material — but every write affordance
  // is hidden rather than left to 403 on click.
  it("hides the assignment controls from a viewer who cannot edit", async () => {
    workspaceMcp.assigned = [wsServer({ enabled: true })];
    workspaceMcp.library = [wsServer({ id: "srv-9", name: "pickable" })];
    render(
      <TestShell>
        <McpConfigTab
          agent={{
            ...baseAgent,
            mcp_config: {
              version: 1,
              mcpServers: { fetch: { command: "uvx" } },
            },
          }}
          runtime={null}
          canEdit={false}
        />
      </TestShell>,
    );

    expect(await screen.findByText("shared-linear")).toBeInTheDocument();
    expect(screen.getByText("fetch")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Add MCP/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /Rename server fetch/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /Edit configuration fetch/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /Delete MCP server fetch/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /Add from workspace/ })).toBeNull();
    expect(screen.queryByRole("switch")).toBeNull();
    expect(screen.queryByRole("button", { name: /Remove shared-linear/i })).toBeNull();
  });

  it("points at workspace Settings when the library is empty", async () => {
    renderTab({ mcp_config: null });

    expect(
      await screen.findByText(/no MCP servers to assign yet/i),
    ).toBeInTheDocument();
  });
});

// The runtime section's Overridden badge has to reflect the REAL precedence:
// Enabled workspace assignments take precedence in supported runtimes.
describe("McpConfigTab effective set", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    workspaceMcp.assigned = [];
    workspaceMcp.library = [];
  });

  it("marks a runtime server shadowed by an assigned server as overridden", async () => {
    workspaceMcp.assigned = [wsServer({ name: "fetch", enabled: true })];
    mockRuntimeCapabilities.mockResolvedValue({
      mcpSupported: true,
      mcpServers: [{ name: "fetch", transport: "stdio", enabled: true, source: "runtime" }],
    });
    renderTab({ mcp_config: null }, onlineRuntime);

    expect(
      await screen.findByText("Overridden by Multica"),
    ).toBeInTheDocument();
  });

  // A switched-off assignment is not sent, so it shadows nothing.
  it("does not mark a runtime server overridden by a disabled assignment", async () => {
    workspaceMcp.assigned = [wsServer({ name: "fetch", enabled: false })];
    mockRuntimeCapabilities.mockResolvedValue({
      mcpSupported: true,
      mcpServers: [{ name: "fetch", transport: "stdio", enabled: true, source: "runtime" }],
    });
    renderTab({ mcp_config: null }, onlineRuntime);

    // "fetch" renders twice — once as the (disabled) assignment, once as the
    // runtime's own server — which is exactly the state under test.
    await waitFor(() => expect(screen.getAllByText("fetch")).toHaveLength(2));
    expect(screen.queryByText("Overridden by Multica")).toBeNull();
  });

  // Antigravity keeps its own server on a name clash and the daemon fails
  // the run, so the badge must not promise that Multica's server wins.
  it("marks a same-named Antigravity runtime server as a conflict", async () => {
    mockRuntimeCapabilities.mockResolvedValue({
      mcpSupported: true,
      mcpServers: [{ name: "fetch", transport: "stdio", enabled: true, source: "User config" }],
    });
    workspaceMcp.assigned = [wsServer({ name: "fetch", enabled: true })];
    renderTab(
      {},
      { ...onlineRuntime, provider: "antigravity" },
    );

    expect(await screen.findByText("Name conflict")).toBeInTheDocument();
    expect(screen.queryByText("Overridden by Multica")).toBeNull();
    expect(
      screen.getByText(/Antigravity loads these servers on every run/),
    ).toBeInTheDocument();
  });

});
