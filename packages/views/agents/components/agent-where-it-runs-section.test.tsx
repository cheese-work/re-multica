// @vitest-environment jsdom

import { beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import type { RuntimeOrder, RuntimeOrderEntry } from "@multica/core/agents/runtime-order";
import type { Agent, AgentRuntime } from "@multica/core/types";
import enAgents from "../../locales/en/agents.json";
import enCommon from "../../locales/en/common.json";
import enRuntimes from "../../locales/en/runtimes.json";

const { getOrder, putOrder, getLimits } = vi.hoisted(() => ({ getOrder: vi.fn(), putOrder: vi.fn(), getLimits: vi.fn() }));
vi.mock("@multica/core/api", () => ({
  api: { getAgentRuntimeOrder: getOrder, updateAgentRuntimeOrder: putOrder, getRuntimeRateLimits: getLimits },
}));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));
vi.mock("../../common/use-viewing-timezone", () => ({ useViewingTimezone: () => "UTC" }));
vi.mock("sonner", () => ({ toast: { error: vi.fn(), success: vi.fn() } }));

import { AgentWhereItRunsSection } from "./agent-where-it-runs-section";

const text = enAgents.runtime_order;
const runtime = (id: string, over: Partial<AgentRuntime> = {}) =>
  ({ id, name: `Claude (${id})`, provider: "claude", daemon_id: `d-${id}`, device_info: id, runtime_mode: "local", status: "online", owner_id: "u-1", ...over }) as AgentRuntime;
const entry = (id: string, blocked = ""): RuntimeOrderEntry => ({
  runtime_id: id, model: "", thinking_level: "", service_tier: "", custom_args: [], blocked, since: "2026-01-01T00:00:00Z",
});
const order = (over: Partial<RuntimeOrder> = {}): RuntimeOrder => ({ enabled: true, held: false, entries: [], last_move: null, ...over });
const agent = { id: "a-1", runtime_id: "one", model: "model-x", custom_args: ["--flag"] } as Agent;
const onManage = vi.fn();

function renderSection(data: RuntimeOrder | Error, runtimes = [runtime("one"), runtime("two")]) {
  if (data instanceof Error) getOrder.mockRejectedValue(data);
  else getOrder.mockResolvedValue(data);
  putOrder.mockImplementation((_id: string, entries: RuntimeOrderEntry[]) => Promise.resolve(order({ entries })));
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <I18nProvider locale="en" resources={{ en: { common: enCommon, agents: enAgents, runtimes: enRuntimes } }}>
        <AgentWhereItRunsSection agent={agent} runtimes={runtimes} currentUserId="u-1" onManage={onManage} />
      </I18nProvider>
    </QueryClientProvider>,
  );
}

describe("AgentWhereItRunsSection", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    getLimits.mockResolvedValue({ rate_limits: null });
  });

  it("makes another machine the backup in one click, with the settings the agent uses now", async () => {
    renderSection(order());
    expect(await screen.findByText("No backup yet. If Claude · one is off, new runs wait.")).toBeInTheDocument();
    expect(screen.getByText(text.where.runs_here)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: `${text.where.use_as_backup}: Claude · two` }));
    await waitFor(() => expect(putOrder).toHaveBeenCalled());
    expect(putOrder.mock.calls[0]?.[1]).toMatchObject([
      { runtime_id: "one", model: "model-x", custom_args: ["--flag"] },
      { runtime_id: "two", model: "model-x", custom_args: [], keep_settings: true },
    ]);
  });

  it("offers only machines that can take the work", async () => {
    renderSection(order(), [
      runtime("one"),
      runtime("same-machine", { daemon_id: "d-one" }),
      runtime("off", { status: "offline" }),
      runtime("paused", { paused_at: "2026-01-01T00:00:00Z" }),
      runtime("other-tool", { provider: "codex" }),
      runtime("private", { owner_id: "u-2", visibility: "private" }),
    ]);
    await screen.findByText(/No backup yet/);
    expect(screen.queryByRole("button", { name: /Use as backup/ })).toBeNull();
  });

  it("names the state of each machine and marks the first one that can take over", async () => {
    renderSection(order({ entries: [entry("one"), entry("two", "paused"), entry("three"), entry("four")] }), [
      runtime("one"), runtime("two"), runtime("three"), runtime("four"),
    ]);
    expect(await screen.findByText(text.where.next_backup)).toBeInTheDocument();
    const rows = screen.getAllByRole("listitem").map((row) => row.textContent);
    expect(rows[0]).toContain(text.where.runs_here);
    expect(rows[1]).toContain(text.blocked.paused);
    expect(rows[2]).toContain(text.where.next_backup);
    expect(rows[3]).toContain(text.ready);
    expect(screen.getByText(text.where.caption)).toBeInTheDocument();
    expect(screen.queryByText(/No backup yet/)).toBeNull();
  });

  it("does not promise a move while moves are off or held, and never resumes a hold by itself", async () => {
    renderSection(order({ enabled: false, held: true, entries: [entry("one")] }));
    expect(await screen.findByText(text.state_held)).toBeInTheDocument();
    expect(screen.getByText(text.state_off)).toBeInTheDocument();
    expect(screen.queryByText(text.where.caption)).toBeNull();
    expect(screen.queryByText(text.where.next_backup)).toBeNull();
    expect(screen.queryByRole("button", { name: /Use as backup/ })).toBeNull();
  });

  it("still shows the machine in use after a manual change to one outside the list", async () => {
    renderSection(order({ held: true, entries: [entry("two"), entry("three")] }), [runtime("one"), runtime("two"), runtime("three")]);
    await screen.findByText(text.state_held);
    const rows = screen.getAllByRole("listitem").map((row) => row.textContent);
    expect(rows).toHaveLength(3);
    expect(rows[0]).toContain(`one`);
    expect(rows[0]).toContain(text.where.runs_here);
  });

  it("says where the agent was moved from", async () => {
    renderSection(order({
      entries: [entry("two"), entry("one")],
      last_move: { from_runtime_id: "two", to_runtime_id: "one", reason: "offline", applied: true, created_at: "" },
    }));
    expect(await screen.findByText("Moved here from Claude · two.")).toBeInTheDocument();
  });

  it("titles each row by tool, with the machine below, so rows on one machine differ", async () => {
    const onBox = (id: string, provider: string) =>
      runtime(id, { provider, daemon_id: "d-box", device_info: "box", name: `${provider} (box)` });
    renderSection(order({ entries: [entry("one"), entry("two")] }), [onBox("one", "codex"), onBox("two", "antigravity")]);
    await screen.findByText("Antigravity");
    const rows = screen.getAllByRole("listitem");
    expect(within(rows[0]!).getByText("Codex")).toBeInTheDocument();
    expect(within(rows[1]!).getByText("Antigravity")).toBeInTheDocument();
    expect(within(rows[1]!).getByText("box")).toBeInTheDocument();
  });

  it("shows the quota left as upstream words it", async () => {
    getLimits.mockResolvedValue({
      rate_limits: {
        plan_type: "", observed_at: new Date().toISOString(), credits: null,
        windows: [{ kind: "session", used_percent: 38, window_minutes: 300, resets_at: new Date(Date.now() + 3_600_000).toISOString() }],
      },
    });
    renderSection(order(), [runtime("one")]);
    expect(await screen.findByText("62% left · 5-hour session")).toBeInTheDocument();
  });

  it("says when the order cannot be loaded and offers no change", async () => {
    renderSection(new Error("nope"));
    expect(await screen.findByText(text.load_failed)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Use as backup/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: text.where.manage }));
    expect(onManage).toHaveBeenCalled();
  });
});
