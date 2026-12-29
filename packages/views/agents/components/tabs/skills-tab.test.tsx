// @vitest-environment jsdom

import { describe, it, expect, vi, beforeEach } from "vitest";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { I18nProvider } from "@multica/core/i18n/react";
import { createQueryClient } from "@multica/core/query-client";
import { skillDetailOptions, skillListOptions } from "@multica/core/workspace/queries";
import enCommon from "../../../locales/en/common.json";
import enAgents from "../../../locales/en/agents.json";

const TEST_RESOURCES = { en: { common: enCommon, agents: enAgents } };

const mockListSkills = vi.hoisted(() => vi.fn());
const mockGetSkill = vi.hoisted(() => vi.fn());
const mockSetAgentSkillEnabled = vi.hoisted(() => vi.fn());
const mockSetAgentRuntimeSkillEnabled = vi.hoisted(() => vi.fn());
const mockRemoveAgentSkill = vi.hoisted(() => vi.fn());
const mockRuntimeCapabilities = vi.hoisted(() => vi.fn());

// ApiError mirrors the production export. The tab branches on
// `instanceof ApiError` for the 403 permission notice, so the class identity
// must match the one the mocked query rejects with.
const { ApiError } = vi.hoisted(() => {
  class ApiError extends Error {
    status: number;
    statusText: string;
    constructor(message: string, status: number, statusText: string) {
      super(message);
      this.status = status;
      this.statusText = statusText;
    }
  }
  return { ApiError };
});

vi.mock("@multica/core/hooks", () => ({
  useWorkspaceId: () => "ws-1",
}));

vi.mock("@multica/core/api", () => ({
  api: {
    listSkills: (...args: unknown[]) => mockListSkills(...args),
    getSkill: (...args: unknown[]) => mockGetSkill(...args),
    setAgentSkills: vi.fn(),
    setAgentSkillEnabled: (...args: unknown[]) => mockSetAgentSkillEnabled(...args),
    setAgentRuntimeSkillEnabled: (...args: unknown[]) =>
      mockSetAgentRuntimeSkillEnabled(...args),
    removeAgentSkill: (...args: unknown[]) => mockRemoveAgentSkill(...args),
  },
  ApiError,
}));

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

import { SkillsTab } from "./skills-tab";

const agent: Agent = {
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
  created_at: "2026-04-16T00:00:00Z",
  updated_at: "2026-04-16T00:00:00Z",
  archived_at: null,
  archived_by: null,
};

const onlineRuntime: AgentRuntime = {
  id: "runtime-1",
  workspace_id: "ws-1",
  daemon_id: "daemon-1",
  name: "Codex (Mac)",
  runtime_mode: "local",
  provider: "codex",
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

function renderSkillsTab(
  agentOverrides: Partial<Agent> = {},
  runtime: AgentRuntime | null = null,
  currentUserId: string | null = "user-1",
) {
  const queryClient = createQueryClient();
  const defaults = queryClient.getDefaultOptions();
  queryClient.setDefaultOptions({
    ...defaults,
    queries: { ...defaults.queries, retry: false },
  });

  const view = render(
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      <QueryClientProvider client={queryClient}>
        <SkillsTab
          agent={{ ...agent, ...agentOverrides }}
          runtime={runtime}
          currentUserId={currentUserId}
        />
      </QueryClientProvider>
    </I18nProvider>,
  );
  return { ...view, queryClient };
}

describe("SkillsTab", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockListSkills.mockResolvedValue([]);
    mockSetAgentSkillEnabled.mockResolvedValue(undefined);
    mockSetAgentRuntimeSkillEnabled.mockResolvedValue(undefined);
    mockRemoveAgentSkill.mockResolvedValue(undefined);
    mockRuntimeCapabilities.mockResolvedValue({
      skills: [],
      supported: true,
      mcpServers: [],
      mcpSupported: true,
    });
  });

  it("separates workspace assignments from inherited runtime skills", async () => {
    renderSkillsTab();

    expect(
      await screen.findByText("Assigned to agent"),
    ).toBeInTheDocument();
    expect(screen.getByText("Inherited from runtime")).toBeInTheDocument();
    expect(screen.getByText(/Assign a local runtime/i)).toBeInTheDocument();
  });

  it("lists a restricted skill by name without opening it, and keeps it toggleable and removable", async () => {
    renderSkillsTab({
      skills: [
        { id: "skill-1", name: "Review changes", enabled: true },
        { id: "skill-2", name: "Pricing playbook", enabled: true, restricted: true },
      ],
    });

    const row = await screen.findByTestId("restricted-skill-row");
    expect(row).toHaveTextContent("Pricing playbook");
    expect(row).toHaveTextContent("This agent still uses it, but you don't have access.");
    expect(row.closest("button")).toBeNull();
    expect(screen.getByRole("switch", { name: /Pricing playbook/ })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Pricing playbook/ })).toBeInTheDocument();
    expect(screen.getByText("Review changes")).toBeInTheDocument();
  });

  // An agent's skill entries are id and name; the description is the skill's.
  it("describes an assigned skill from the workspace skills", async () => {
    mockListSkills.mockResolvedValue([
      { id: "skill-1", name: "Review changes", description: "Review a patch" },
      { id: "skill-9", name: "Unassigned", description: "Not on this agent" },
    ]);
    renderSkillsTab({
      skills: [
        { id: "skill-1", name: "Review changes", enabled: true },
        { id: "skill-3", name: "Undescribed", enabled: true },
      ],
    });

    expect(await screen.findByText("Review a patch")).toBeInTheDocument();
    expect(screen.getByText("No description")).toBeInTheDocument();
    expect(screen.queryByText("Not on this agent")).not.toBeInTheDocument();
  });

  it("does not call a skill undescribed before the workspace skills have loaded", async () => {
    mockListSkills.mockImplementation(() => new Promise(() => {}));
    renderSkillsTab({
      skills: [{ id: "skill-1", name: "Review changes", enabled: true }],
    });

    expect(await screen.findByText("Review changes")).toBeInTheDocument();
    expect(screen.queryByText("No description")).not.toBeInTheDocument();
  });

  it("closes an open skill once a refetch says the viewer lost access", async () => {
    const user = userEvent.setup();
    mockGetSkill.mockResolvedValue({
      id: "skill-1",
      name: "Review changes",
      description: "Review a patch",
      content: "SECRET BODY",
      files: [{ id: "file-1", path: "notes.md" }],
    });
    const { queryClient } = renderSkillsTab({
      skills: [{ id: "skill-1", name: "Review changes", enabled: true }],
    });

    await user.click(screen.getByText("Review changes"));
    expect(await screen.findByText("SECRET BODY")).toBeInTheDocument();

    mockGetSkill.mockRejectedValue(new ApiError("forbidden", 403, "Forbidden"));
    await act(() => queryClient.invalidateQueries());

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByText("SECRET BODY")).toBeNull();
    expect(screen.queryByText("notes.md")).toBeNull();
  });

  it("closes an open preview after a cached denial and allows reopening with restored access", async () => {
    const user = userEvent.setup();
    mockGetSkill.mockResolvedValue({
      id: "skill-1",
      name: "Review changes",
      content: "Review instructions",
      files: [],
    });
    const { queryClient } = renderSkillsTab({
      skills: [{ id: "skill-1", name: "Review changes", enabled: true }],
    });

    await user.click(screen.getByText("Review changes"));
    expect(await screen.findByText("Review instructions")).toBeInTheDocument();
    act(() => {
      queryClient.setQueryData(skillDetailOptions("ws-1", "skill-1").queryKey, null);
    });

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByText("Review instructions")).toBeNull();

    mockGetSkill.mockResolvedValue({
      id: "skill-1",
      name: "Review changes",
      content: "Restored instructions",
      files: [],
    });
    await user.click(screen.getByText("Review changes"));
    expect(await screen.findByText("Restored instructions")).toBeInTheDocument();
    expect(mockGetSkill).toHaveBeenCalledTimes(2);
  });

  it.each(["preview", "picker"])("hides workspace skills and closes the %s after list access is lost", async (dialog) => {
    const user = userEvent.setup();
    const availableSkills = [
      { id: "skill-1", name: "Review changes", description: "Review a patch" },
      { id: "skill-2", name: "Release checklist", description: "Prepare a release" },
    ];
    mockListSkills.mockResolvedValue(availableSkills);
    mockGetSkill.mockResolvedValue({
      id: "skill-1",
      name: "Review changes",
      content: "Review instructions",
      files: [],
    });
    mockRuntimeCapabilities.mockResolvedValue({
      skills: [{ key: "local-review", name: "Local review", source_path: "/skills/local-review" }],
      supported: true,
    });
    const { queryClient } = renderSkillsTab({
      skills: [{ id: "skill-1", name: "Review changes", enabled: true }],
    }, onlineRuntime);
    expect(await screen.findByText("Review a patch")).toBeInTheDocument();

    if (dialog === "preview") {
      await user.click(screen.getByText("Review changes"));
      expect(await screen.findByText("Review instructions")).toBeInTheDocument();
    } else {
      await user.click(screen.getByRole("button", { name: "Add skill" }));
      expect(await screen.findByText("Release checklist")).toBeInTheDocument();
    }

    mockListSkills.mockRejectedValue(new ApiError("forbidden", 403, "Forbidden"));
    const queryKey = skillListOptions("ws-1").queryKey;
    const refetchList = () => act(async () => {
      await queryClient.invalidateQueries({ queryKey, exact: true });
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    await refetchList();

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByText("Review changes")).toBeNull();
    expect(screen.queryByText("Review a patch")).toBeNull();
    expect(screen.queryByRole("button", { name: "Add skill" })).toBeNull();
    expect(screen.getByText("Local review")).toBeInTheDocument();

    mockListSkills.mockRejectedValue(new ApiError("slow down", 429, "Too Many Requests"));
    await refetchList();
    expect(screen.queryByText("Review a patch")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();

    mockListSkills.mockResolvedValue(availableSkills);
    await refetchList();
    expect(await screen.findByText("Review a patch")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("opens a skill on the first click after access comes back", async () => {
    const user = userEvent.setup();
    const body = {
      id: "skill-1",
      name: "Review changes",
      description: "Review a patch",
      content: "SECRET BODY",
      files: [],
    };
    mockGetSkill.mockResolvedValue(body);
    const { queryClient } = renderSkillsTab({
      skills: [{ id: "skill-1", name: "Review changes", enabled: true }],
    });

    await user.click(screen.getByText("Review changes"));
    expect(await screen.findByText("SECRET BODY")).toBeInTheDocument();
    mockGetSkill.mockRejectedValue(new ApiError("forbidden", 403, "Forbidden"));
    await act(() => queryClient.invalidateQueries());
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    mockGetSkill.mockRejectedValue(new ApiError("slow down", 429, "Too Many Requests"));
    await user.click(screen.getByText("Review changes"));
    await waitFor(() => expect(mockGetSkill).toHaveBeenCalledTimes(3));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByText("SECRET BODY")).toBeNull();

    mockGetSkill.mockResolvedValue({ ...body, content: "Restored instructions" });
    await user.click(screen.getByText("Review changes"));
    expect(await screen.findByText("Restored instructions")).toBeInTheDocument();
    expect(mockGetSkill).toHaveBeenCalledTimes(4);
    expect(screen.queryByText("SECRET BODY")).toBeNull();
  });

  it("keeps an open skill readable when a background refresh fails for another reason", async () => {
    const user = userEvent.setup();
    mockGetSkill.mockResolvedValue({
      id: "skill-1",
      name: "Review changes",
      description: "Review a patch",
      content: "SECRET BODY",
      files: [],
    });
    const { queryClient } = renderSkillsTab({
      skills: [{ id: "skill-1", name: "Review changes", enabled: true }],
    });

    await user.click(screen.getByText("Review changes"));
    expect(await screen.findByText("SECRET BODY")).toBeInTheDocument();

    mockGetSkill.mockRejectedValue(new ApiError("slow down", 429, "Too Many Requests"));
    await act(() => queryClient.invalidateQueries());
    await waitFor(() => expect(mockGetSkill).toHaveBeenCalledTimes(2));

    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(screen.getByText("SECRET BODY")).toBeInTheDocument();
  });

  it("disables an assigned skill without removing it", async () => {
    const user = userEvent.setup();
    renderSkillsTab({
      skills: [
        {
          id: "skill-1",
          name: "Review changes",
          enabled: true,
        },
      ],
    });

    await user.click(screen.getByRole("switch", { name: /Toggle Review changes/i }));

    expect(mockSetAgentSkillEnabled).toHaveBeenCalledWith(
      "agent-1",
      "skill-1",
      false,
    );
    expect(mockRemoveAgentSkill).not.toHaveBeenCalled();
  });

  it("shows inherited skills discovered from the assigned runtime", async () => {
    mockRuntimeCapabilities.mockResolvedValue({
      skills: [
        {
          key: "local-review",
          name: "Local review",
          description: "Host-level review workflow",
          source_path: "~/.codex/skills/local-review",
          provider: "codex",
          root: "provider",
          file_count: 2,
        },
      ],
      supported: true,
      mcpServers: [],
      mcpSupported: true,
    });

    renderSkillsTab({}, onlineRuntime);

    expect(await screen.findByText("Local review")).toBeInTheDocument();
    expect(screen.getByText("Host-level review workflow")).toBeInTheDocument();
  });

  it("turns a controllable inherited skill off for this agent", async () => {
    const user = userEvent.setup();
    mockRuntimeCapabilities.mockResolvedValue({
      skills: [
        {
          key: "local-review",
          name: "Local review",
          source_path: "~/.codex/skills/local-review",
          provider: "codex",
          root: "provider",
          can_disable: true,
          file_count: 1,
        },
      ],
      supported: true,
      mcpServers: [],
      mcpSupported: true,
    });

    renderSkillsTab({}, onlineRuntime);
    await user.click(
      await screen.findByRole("switch", {
        name: /Toggle inherited Local review/i,
      }),
    );

    expect(mockSetAgentRuntimeSkillEnabled).toHaveBeenCalledWith("agent-1", {
      runtime_id: "runtime-1",
      root: "provider",
      key: "local-review",
      name: "Local review",
      plugin: undefined,
      enabled: false,
    });
  });

  it("renders a persisted inherited-skill override as off", async () => {
    mockRuntimeCapabilities.mockResolvedValue({
      skills: [
        {
          key: "local-review",
          name: "Local review",
          source_path: "~/.codex/skills/local-review",
          provider: "codex",
          root: "provider",
          can_disable: true,
          file_count: 1,
        },
      ],
      supported: true,
      mcpServers: [],
      mcpSupported: true,
    });

    renderSkillsTab(
      {
        disabled_runtime_skills: [
          {
            runtime_id: "runtime-1",
            provider: "codex",
            root: "provider",
            key: "local-review",
          },
        ],
      },
      onlineRuntime,
    );

    expect(
      await screen.findByRole("switch", {
        name: /Toggle inherited Local review/i,
      }),
    ).not.toBeChecked();
  });

  it("shows a permission notice when capability discovery is forbidden", async () => {
    mockRuntimeCapabilities.mockRejectedValue(
      new ApiError("insufficient permissions", 403, "Forbidden"),
    );

    renderSkillsTab({}, onlineRuntime);

    expect(
      await screen.findByText(
        "You don't have permission to view this runtime's skills.",
      ),
    ).toBeInTheDocument();
  });

  it("does not discover skills for another member's private runtime", async () => {
    renderSkillsTab({}, { ...onlineRuntime, owner_id: "user-2" }, "admin-1");

    expect(
      await screen.findByText(
        "You don't have permission to view this runtime's skills.",
      ),
    ).toBeInTheDocument();
    expect(mockRuntimeCapabilities).not.toHaveBeenCalled();
  });

  it("shows a retry notice when capability discovery fails", async () => {
    mockRuntimeCapabilities.mockRejectedValue(
      new Error("daemon did not respond within 3 minutes"),
    );

    renderSkillsTab({}, onlineRuntime);

    expect(
      await screen.findByText("Couldn't discover runtime skills. Try again."),
    ).toBeInTheDocument();
  });
});
