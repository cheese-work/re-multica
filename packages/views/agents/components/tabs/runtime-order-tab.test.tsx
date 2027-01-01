// @vitest-environment jsdom

import { beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import type { RuntimeOrder, RuntimeOrderEntry } from "@multica/core/agents/runtime-order";
import { Dialog, DialogContent } from "@multica/ui/components/ui/dialog";
import type { Agent, AgentRuntime, MemberWithUser } from "@multica/core/types";
import enAgents from "../../../locales/en/agents.json";
import enRuntimes from "../../../locales/en/runtimes.json";
import enCommon from "../../../locales/en/common.json";

const { getOrder, putOrder, listWorkspaces, updateWorkspace } = vi.hoisted(() => ({
  getOrder: vi.fn(),
  putOrder: vi.fn(),
  listWorkspaces: vi.fn(),
  updateWorkspace: vi.fn(),
}));
vi.mock("@multica/core/api", () => ({
  api: { getAgentRuntimeOrder: getOrder, updateAgentRuntimeOrder: putOrder, listWorkspaces, updateWorkspace },
}));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));
vi.mock("sonner", () => ({ toast: { error: vi.fn(), success: vi.fn() } }));
vi.mock("@multica/core/runtimes", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/runtimes")>()),
  runtimeModelsOptions: () => ({ queryKey: ["models"], queryFn: () => ({ supported: true, models: [] }) }),
}));
vi.mock("../inspector/model-picker", () => ({
  ModelPicker: ({ value, onChange }: { value: string; onChange: (next: string) => void }) => (
    <input aria-label="model" value={value} onChange={(event) => onChange(event.target.value)} />
  ),
}));
vi.mock("../inspector/runtime-picker", () => ({
  RuntimePicker: ({ runtimes, onChange }: { runtimes: AgentRuntime[]; onChange: (id: string) => void }) => (
    <>
      {runtimes.map((r) => (
        <button key={r.id} type="button" onClick={() => onChange(r.id)}>{`pick ${r.id}`}</button>
      ))}
    </>
  ),
}));

import { RuntimeOrderTab } from "./runtime-order-tab";

const text = enAgents.runtime_order;
const runtime = (id: string, provider = "claude") =>
  ({ id, name: `Claude (${id})`, provider, daemon_id: `d-${id}`, device_info: id, runtime_mode: "local", status: "online", owner_id: "u-1" }) as AgentRuntime;
const entry = (id: string, over: Partial<RuntimeOrderEntry> = {}): RuntimeOrderEntry => ({
  runtime_id: id, model: "", thinking_level: "", service_tier: "", custom_args: [], blocked: "", since: "2026-01-01T00:00:00Z", ...over,
});
const order = (over: Partial<RuntimeOrder> = {}): RuntimeOrder => ({ enabled: true, held: false, entries: [], last_move: null, ...over });
const agent = { id: "a-1", runtime_id: "rt-1", model: "model-x", custom_args: ["--flag"] } as Agent;
const onDirtyChange = vi.fn();

const defaultRuntimes = [runtime("rt-1"), runtime("rt-2"), runtime("rt-3"), runtime("cloud", "qoder_cloud")];

async function renderTab(data: RuntimeOrder, role = "owner", runtimes = defaultRuntimes) {
  getOrder.mockResolvedValue(data);
  putOrder.mockImplementation((_id: string, entries: RuntimeOrderEntry[]) => Promise.resolve(order({ entries })));
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <I18nProvider locale="en" resources={{ en: { common: enCommon, agents: enAgents, runtimes: enRuntimes } }}>
        <RuntimeOrderTab
          agent={agent}
          runtimes={runtimes}
          members={[{ user_id: "u-1", role } as MemberWithUser]}
          currentUserId="u-1"
          onDirtyChange={onDirtyChange}
        />
      </I18nProvider>
    </QueryClientProvider>,
  );
  await screen.findByText(text.list_title);
}

describe("RuntimeOrderTab", () => {
  beforeEach(() => vi.clearAllMocks());

  it("starts a list with the runtime in use and its settings, and never offers a managed cloud runtime", async () => {
    await renderTab(order());
    expect(screen.getByText(text.empty)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "pick cloud" })).toBeNull();
    expect(screen.getByRole("button", { name: text.save })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "pick rt-2" }));
    expect(onDirtyChange).toHaveBeenLastCalledWith(true);
    fireEvent.click(screen.getByRole("button", { name: text.save }));
    await waitFor(() => expect(putOrder).toHaveBeenCalled());
    expect(putOrder.mock.calls[0]?.[1]).toMatchObject([
      { runtime_id: "rt-1", model: "model-x", custom_args: ["--flag"] },
      { runtime_id: "rt-2", model: "" },
    ]);
    await waitFor(() => expect(onDirtyChange).toHaveBeenLastCalledWith(false));
  });

  it("leaves the settings of entries nobody edited to the server", async () => {
    await renderTab(order({ entries: [entry("rt-1", { model: "old" }), entry("rt-2")] }));
    fireEvent.click(screen.getByRole("button", { name: "pick rt-3" }));
    fireEvent.click(screen.getByRole("button", { name: text.save }));
    await waitFor(() => expect(putOrder).toHaveBeenCalled());
    expect(putOrder.mock.calls[0]?.[1]).toMatchObject([
      { runtime_id: "rt-1", model: "model-x", keep_settings: true },
      { runtime_id: "rt-2", keep_settings: true },
      { runtime_id: "rt-3", keep_settings: false },
    ]);
  });

  it("adds the runtime in use with the agent's settings after a manual move", async () => {
    await renderTab(order({ held: true, entries: [entry("rt-2")] }));
    expect(screen.getByRole("button", { name: text.resume })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "pick rt-1" }));
    fireEvent.click(screen.getByRole("button", { name: text.save }));
    await waitFor(() => expect(putOrder).toHaveBeenCalled());
    expect(putOrder.mock.calls[0]?.[1]).toMatchObject([
      { runtime_id: "rt-2", keep_settings: true },
      { runtime_id: "rt-1", model: "model-x", custom_args: ["--flag"], keep_settings: true },
    ]);
  });

  it("lets arrow keys reach the drag inside the settings dialog, which stops them", async () => {
    getOrder.mockResolvedValue(order({ entries: [entry("rt-1"), entry("rt-2")] }));
    render(
      <QueryClientProvider client={new QueryClient()}>
        <I18nProvider locale="en" resources={{ en: { common: enCommon, agents: enAgents } }}>
          <Dialog open>
            <DialogContent>
              <RuntimeOrderTab agent={agent} runtimes={[]} members={[]} currentUserId="u-1" onDirtyChange={onDirtyChange} />
            </DialogContent>
          </Dialog>
        </I18nProvider>
      </QueryClientProvider>,
    );
    const grip = (await screen.findAllByRole("button", { name: /^Move (?!.* (?:up|down)$)/ }))[1]!;
    const seen = vi.fn();
    const listener = (event: KeyboardEvent) => seen(event.code);
    document.addEventListener("keydown", listener);
    fireEvent.keyDown(grip, { key: " ", code: "Space" });
    await waitFor(() => expect(grip).toHaveAttribute("aria-pressed", "true"));
    seen.mockClear();
    fireEvent.keyDown(grip, { key: "ArrowUp", code: "ArrowUp" });
    document.removeEventListener("keydown", listener);
    expect(seen.mock.calls).toEqual([["ArrowUp"]]);
  });

  it("renders ranks in DOM order across interleaved machines", async () => {
    const ids = ["rt-1", "rt-2", "rt-3", "rt-4"];
    await renderTab(order({ entries: ids.map((id) => entry(id)) }), "owner", ids.map((id, index) => {
      const host = index === 2 ? "x99" : "e5";
      return {
        ...runtime(id),
        name: `Claude (congvc-${host})`,
        metadata: { host_id: `fixture-${host}` },
        paused_at: host === "x99" ? "2026-01-01T00:00:00Z" : null,
      };
    }));
    const ranks = screen.getAllByText(/^[1-4]$/);
    expect(ranks.map((rank) => rank.textContent)).toEqual(["1", "2", "3", "4"]);
    const warning = screen.getByText("1 paused");
    for (const [index, rank] of ranks.entries()) {
      const row = rank.parentElement!;
      expect(within(row).getByText(index === 2 ? "Claude · X99" : "Claude · E5")).toBeVisible();
      expect(row.contains(warning)).toBe(index === 2);
    }
    expect(putOrder).not.toHaveBeenCalled();
  });

  it("moves the offline daemon past the adjacent stored entry on another machine", async () => {
    const x99 = { host_id: "fixture-x99" };
    await renderTab(order({ entries: [entry("rt-1"), entry("rt-2"), entry("rt-3", { blocked: "offline" })] }), "owner", [
      { ...runtime("rt-1"), name: "Claude (congvc-x99)", metadata: x99 },
      runtime("rt-2"),
      { ...runtime("rt-3", "codex"), name: "Codex (congvc-x99-rc-sysadmin)", metadata: x99, status: "offline" },
    ]);
    expect(screen.getByText("Claude · X99")).toBeVisible();
    expect(screen.getByRole("button", { name: "Move Claude · X99 · congvc-x99 up" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Move Codex · X99 · congvc-x99-rc-sysadmin down" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Move Codex · X99 · congvc-x99-rc-sysadmin up" }));
    fireEvent.click(screen.getByRole("button", { name: text.save }));
    await waitFor(() => expect(putOrder.mock.calls[0]?.[1]).toMatchObject([
      { runtime_id: "rt-1" }, { runtime_id: "rt-3" }, { runtime_id: "rt-2" },
    ]));
  });

  it("shows the state of each entry, also one this version does not know", async () => {
    await renderTab(order({ entries: [entry("rt-1"), entry("rt-2", { blocked: "paused" }), entry("rt-3", { blocked: "out_of_quota" })] }));
    expect(screen.getByText(text.in_use)).toBeInTheDocument();
    expect(screen.getByText(text.ready)).toBeInTheDocument();
    expect(screen.getByText(text.blocked.paused)).toBeInTheDocument();
    expect(screen.getByText(text.blocked_unknown)).toBeInTheDocument();
  });

  it("locks the runtime in use and says why, and states what clearing the list does", async () => {
    await renderTab(order({ entries: [entry("rt-1"), entry("rt-2")] }));
    const removes = () => screen.getAllByRole("button", { name: /^Remove / });
    expect(removes()[0]).toBeDisabled();
    expect(screen.getByText(text.remove_current_locked, { exact: false })).toBeInTheDocument();
    fireEvent.click(removes()[1]!);
    expect(removes()[0]).toBeEnabled();
    fireEvent.click(removes()[0]!);
    expect(screen.getByText(/Saving turns the order off/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: text.save }));
    await waitFor(() => expect(putOrder).toHaveBeenCalledWith("a-1", []));
  });

  it.each([
    [true, "Last move: from"],
    [false, "Would have moved from"],
  ])("says why the agent moved (applied: %s)", async (applied, start) => {
    await renderTab(order({
      enabled: applied,
      entries: [entry("rt-1"), entry("rt-2")],
      last_move: { from_runtime_id: "rt-2", to_runtime_id: "rt-1", reason: "offline", applied, created_at: "2026-01-01T00:00:00Z" },
    }));
    const note = within(screen.getByRole("note"));
    expect(note.getByText(applied ? text.state_on : text.state_off)).toBeInTheDocument();
    expect(note.getByText(new RegExp(start))).toHaveTextContent(/was offline\./);
  });

  it("offers to resume after a manual change by saving the same list", async () => {
    await renderTab(order({ held: true, entries: [entry("rt-1"), entry("rt-2")] }));
    expect(screen.getByText(text.state_held)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: text.resume }));
    await waitFor(() => expect(putOrder.mock.calls[0]?.[1]).toHaveLength(2));
  });

  it("does not show an empty list when loading fails", async () => {
    getOrder.mockRejectedValue(new Error("nope"));
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <I18nProvider locale="en" resources={{ en: { common: enCommon, agents: enAgents } }}>
          <RuntimeOrderTab agent={agent} runtimes={[]} members={[]} currentUserId="u-1" onDirtyChange={onDirtyChange} />
        </I18nProvider>
      </QueryClientProvider>,
    );
    expect(await screen.findByText(text.load_failed)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: text.save })).toBeNull();
  });

  it("opens the help by click", async () => {
    await renderTab(order());
    fireEvent.click(screen.getByRole("button", { name: text.help_label }));
    expect(await screen.findByText(text.help_running)).toBeInTheDocument();
  });

  it("keeps settings per entry until the order is saved, and sends a masked value back", async () => {
    await renderTab(order({ entries: [entry("rt-1"), entry("rt-2", { custom_args: ["--api-key", "****"] })] }));
    fireEvent.click(screen.getAllByRole("button", { name: /^Settings for / })[1]!);
    fireEvent.change(await screen.findByLabelText("model"), { target: { value: "model-y" } });
    const args = screen.getByRole("textbox", { name: enAgents.tabs.custom_args });
    fireEvent.change(args, { target: { value: "--api-key\n****\n\n --verbose " } });
    fireEvent.click(screen.getByRole("button", { name: text.settings_apply }));
    expect(putOrder).not.toHaveBeenCalled();
    fireEvent.click(await screen.findByRole("button", { name: text.save }));
    await waitFor(() => expect(putOrder).toHaveBeenCalled());
    expect(putOrder.mock.calls[0]?.[1]).toMatchObject([
      { runtime_id: "rt-1", model: "model-x", keep_settings: true },
      { runtime_id: "rt-2", model: "model-y", custom_args: ["--api-key", "****", "--verbose"], keep_settings: false },
    ]);
  });

  it("states the effect before turning automatic moves on, and keeps the other workspace settings", async () => {
    listWorkspaces.mockResolvedValue([{ id: "ws-1", settings: { other: 1 } }]);
    updateWorkspace.mockResolvedValue({});
    await renderTab(order({ enabled: false }));
    fireEvent.click(screen.getByRole("switch", { name: text.switch_label }));
    expect(await screen.findByText(text.switch_confirm_effect)).toBeInTheDocument();
    expect(updateWorkspace).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: text.switch_confirm }));
    await waitFor(() =>
      expect(updateWorkspace).toHaveBeenCalledWith("ws-1", { settings: { other: 1, runtime_fallback_enabled: true } }),
    );
  });

  it("locks the switch for a member and says why", async () => {
    await renderTab(order(), "member");
    expect(screen.getByRole("switch", { name: text.switch_label })).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByText(text.switch_locked)).toBeInTheDocument();
  });
});
