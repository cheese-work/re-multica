// @vitest-environment jsdom

import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { I18nProvider } from "@multica/core/i18n/react";
import type { Agent, AgentRuntime, AgentTask } from "@multica/core/types";
import enCommon from "../../locales/en/common.json";
import enAgents from "../../locales/en/agents.json";
import { AgentHealthNotices } from "./agent-health-notices";

vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));

const tasksRef = vi.hoisted(() => ({ current: [] as AgentTask[] }));
const modelsRef = vi.hoisted(() => ({ current: [] as { id: string; label: string }[] }));

vi.mock("@multica/core/agents", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/agents")>()),
  agentTasksOptions: () => ({
    queryKey: ["agent-tasks"],
    initialPageParam: undefined,
    getNextPageParam: () => undefined,
    queryFn: () => Promise.resolve({ tasks: tasksRef.current, nextCursor: null }),
  }),
}));
vi.mock("@multica/core/runtimes", () => ({
  refreshRuntimeModels: vi.fn(),
  runtimeModelsOptions: (runtimeId: string | null) => ({
    queryKey: ["models", runtimeId],
    enabled: Boolean(runtimeId),
    queryFn: () => Promise.resolve({ models: modelsRef.current, supported: true }),
  }),
}));

const agent = { id: "agent-1", model: "custom:beta:model-a", custom_args: [] } as unknown as Agent;
const runtime = { id: "rt-1", status: "online", provider: "hermes" } as AgentRuntime;

function Notice({ children, action }: { children: React.ReactNode; action?: React.ReactNode }) {
  return <div role="status">{children}{action}</div>;
}

function renderNotices(canEdit = true) {
  render(
    <I18nProvider locale="en" resources={{ en: { common: enCommon, agents: enAgents } }}>
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <AgentHealthNotices agent={agent} runtime={runtime} canEdit={canEdit} Notice={Notice} />
      </QueryClientProvider>
    </I18nProvider>,
  );
}

const failed = (hour: number) =>
  ({
    status: "failed",
    failure_reason: "agent_error.provider_server_error",
    error: `boom ${hour}`,
    completed_at: `2026-01-01T0${hour}:00:00Z`,
  }) as AgentTask;

describe("AgentHealthNotices", () => {
  beforeEach(() => {
    tasksRef.current = [];
    modelsRef.current = [{ id: "custom:alpha:model-a", label: "model-a" }];
  });

  it("warns about an unknown provider and about runs that keep failing", async () => {
    tasksRef.current = [failed(1), failed(2)];
    renderNotices();
    expect(await screen.findByText(/has no provider custom:beta/)).toBeInTheDocument();
    expect(await screen.findByText(/The last 2 runs failed/)).toBeInTheDocument();
    expect(screen.getByText("boom 2")).toBeInTheDocument();
  });

  it("keeps the model check from someone who cannot change the model", async () => {
    tasksRef.current = [failed(1), failed(2)];
    renderNotices(false);
    expect(await screen.findByText(/The last 2 runs failed/)).toBeInTheDocument();
    expect(screen.queryByText(/has no provider/)).not.toBeInTheDocument();
  });
});
