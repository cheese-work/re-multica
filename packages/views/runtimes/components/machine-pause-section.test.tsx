// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "@multica/core/i18n/react";
import { WorkspaceSlugProvider } from "@multica/core/paths";
import { agentListOptions, memberListOptions, workspaceListOptions } from "@multica/core/workspace/queries";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import type { AgentRuntime } from "@multica/core/types";
import enRuntimes from "../../locales/en/runtimes.json";
import { NavigationProvider, type NavigationAdapter } from "../../navigation";
import { MachinePauseSection } from "./machine-pause-section";

const updateRuntime = vi.hoisted(() => vi.fn());
const getMachineShutdownState = vi.hoisted(() => vi.fn());
const getMachineRuns = vi.hoisted(() => vi.fn());
const drainMachine = vi.hoisted(() => vi.fn());
const getAgentRuntimeOrder = vi.hoisted(() => vi.fn());
const updateAgentRuntimeOrder = vi.hoisted(() => vi.fn());
vi.mock("@multica/core/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/api")>()),
  api: {
    updateRuntime, getMachineShutdownState, getMachineRuns, drainMachine, getAgentRuntimeOrder, updateAgentRuntimeOrder,
  },
}));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));
vi.mock("@multica/core/auth", () => ({
  useAuthStore: (select: (state: object) => unknown) => select({ user: { id: "u-1" } }),
}));

const text = enRuntimes.machine.pause;
const shutdown = enRuntimes.machine.shutdown;
const drain = enRuntimes.machine.drain;
const paused = { paused_at: "2026-12-24T00:00:00Z" };

function runtime(id: string, pause: Partial<AgentRuntime> = {}): AgentRuntime {
  return {
    id, workspace_id: "ws-1", daemon_id: "d-1", name: id, runtime_mode: "local", provider: "claude",
    launch_header: "", status: "online", device_info: "", metadata: {}, owner_id: "u-1",
    visibility: "private", last_seen_at: null, created_at: "", updated_at: "", ...pause,
  };
}

const navigation: NavigationAdapter = {
  push: vi.fn(), replace: vi.fn(), back: vi.fn(), pathname: "/acme/runtimes", hash: "",
  searchParams: new URLSearchParams(), getShareableUrl: (path) => path,
};

function run(patch: object = {}) {
  return {
    task_id: "t-1", agent_id: "a-1", issue_id: "i-1", issue_number: 118, issue_title: "Write the notes",
    state: "running", backup_runtime_id: "rt-9", stays_reason: "", ...patch,
  };
}

function renderSection(runtimes: AgentRuntime[], editableRuntimeId: string | null = "rt-1", agentOwner = "u-1", daemon = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
  client.setQueryData(agentListOptions("ws-1").queryKey, [
    { id: "a-1", name: "Release writer", runtime_id: "rt-1", owner_id: agentOwner, model: "model-x", custom_args: ["--flag"] },
  ] as never);
  client.setQueryData(memberListOptions("ws-1").queryKey, [{ user_id: "u-1", role: "member" }] as never);
  client.setQueryData(workspaceListOptions().queryKey, [{ id: "ws-1", slug: "acme", issue_prefix: "ORC" }] as never);
  client.setQueryData(runtimeListOptions("ws-1").queryKey, [
    ...runtimes, runtime("rt-9", { daemon_id: "d-9", custom_name: "maple-01" }),
  ]);
  return render(
    <I18nProvider locale="en" resources={{ en: { runtimes: enRuntimes } }}>
      <QueryClientProvider client={client}>
        <WorkspaceSlugProvider slug="acme">
          <NavigationProvider value={navigation}>
            <MachinePauseSection wsId="ws-1" machineName="Studio" runtimes={runtimes} editableRuntimeId={editableRuntimeId} daemon={daemon} />
          </NavigationProvider>
        </WorkspaceSlugProvider>
      </QueryClientProvider>
    </I18nProvider>,
  );
}

describe("MachinePauseSection", () => {
  beforeEach(() => {
    updateRuntime.mockReset().mockResolvedValue({});
    getMachineShutdownState.mockReset().mockResolvedValue({ running: 0, taking_work: true, elsewhere: false });
    getMachineRuns.mockReset().mockResolvedValue([]);
    drainMachine.mockReset().mockResolvedValue(undefined);
    getAgentRuntimeOrder.mockReset().mockResolvedValue({ enabled: true, held: false, entries: [], last_move: null });
    updateAgentRuntimeOrder.mockReset().mockResolvedValue({ enabled: true, held: false, entries: [], last_move: null });
  });

  it("shows recovery and disables Pause for an offline daemon while keeping Drain available", async () => {
    renderSection([runtime("rt-1", { status: "offline" })], "rt-1", "u-1", true);
    expect(screen.getByText("Offline")).toBeInTheDocument();
    expect(screen.getByText("Check the daemon process and its network connection.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: text.pause })).toBeDisabled();
    expect(await screen.findByRole("button", { name: drain.drain })).toBeEnabled();
    expect(updateRuntime).not.toHaveBeenCalled();
  });

  it("states the effect of a drain and drains the machine in one click", async () => {
    getMachineRuns.mockResolvedValue([run()]);
    renderSection([runtime("rt-1")]);
    expect(await screen.findByText("Backup: maple-01")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Release writer" })).toHaveAttribute("href", "/acme/agents/a-1");
    expect(screen.getByRole("link", { name: "ORC-118 Write the notes" })).toHaveAttribute("href", "/acme/issues/ORC-118");

    const button = screen.getByRole("button", { name: drain.drain });
    expect(button).toHaveAccessibleDescription(drain.effect);
    fireEvent.click(button);
    await waitFor(() => expect(drainMachine).toHaveBeenCalledWith("rt-1", undefined));
    await waitFor(() => expect(getMachineRuns).toHaveBeenCalledTimes(2));
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });

  it("shows how far each run is and why one stays", async () => {
    getMachineRuns.mockResolvedValue([
      run({ task_id: "t-1", state: "moved" }),
      run({ task_id: "t-2", state: "moving" }),
      run({ task_id: "t-3", backup_runtime_id: null, stays_reason: "no_backup" }),
      run({ task_id: "t-4", state: "finished", backup_runtime_id: null }),
      run({ task_id: "t-5", issue_id: null, issue_number: null, issue_title: null, stays_reason: "from_a_newer_server" }),
      run({ task_id: "t-6", stays_reason: "project_folder" }),
    ]);
    renderSection([runtime("rt-1", paused)]);
    expect(await screen.findByText("Runs moved: 1 of 6.")).toBeInTheDocument();
    const rows = screen.getAllByRole("listitem");
    expect(rows[0]).toHaveTextContent("Moved to maple-01");
    expect(rows[1]).toHaveTextContent("Moving to maple-01");
    expect(rows[2]).toHaveTextContent(drain.finishing + drain.stays_no_backup);
    expect(rows[3]).toHaveTextContent(drain.finished);
    expect(rows[4]).toHaveTextContent(drain.no_issue);
    expect(rows[4]).toHaveTextContent(drain.stays_cannot_steer);
    expect(rows[5]).toHaveTextContent(drain.stays_project_folder);
    // Nothing more can move, so there is nothing left to drain.
    expect(screen.queryByRole("button", { name: drain.drain })).not.toBeInTheDocument();
  });

  it("offers to drain a paused machine while a run can still move", async () => {
    getMachineRuns.mockResolvedValue([run()]);
    renderSection([runtime("rt-1", paused)]);
    expect(await screen.findByRole("button", { name: drain.drain })).toBeEnabled();
  });

  const stuck = run({ backup_runtime_id: null, stays_reason: "no_backup" });
  const move = drain.move.replace("{{name}}", "maple-01");

  it("gives the agent a backup and moves only that run, in one click", async () => {
    getMachineRuns.mockResolvedValue([stuck]);
    renderSection([runtime("rt-1", paused)]);
    const button = await screen.findByRole("button", { name: move });
    expect(button).toHaveAccessibleDescription(drain.move_effect.replace("{{name}}", "maple-01"));
    fireEvent.click(button);
    await waitFor(() => expect(drainMachine).toHaveBeenCalledWith("rt-1", "t-1"));
    expect(updateAgentRuntimeOrder).toHaveBeenCalledWith("a-1", [
      expect.objectContaining({ runtime_id: "rt-1", model: "model-x", custom_args: ["--flag"], keep_settings: true }),
      expect.objectContaining({ runtime_id: "rt-9", model: "model-x", custom_args: [] }),
    ]);
  });

  it("moves nothing when the backup could not be saved", async () => {
    updateAgentRuntimeOrder.mockRejectedValue(new Error("no"));
    getMachineRuns.mockResolvedValue([stuck]);
    renderSection([runtime("rt-1", paused)]);
    fireEvent.click(await screen.findByRole("button", { name: move }));
    await waitFor(() => expect(updateAgentRuntimeOrder).toHaveBeenCalled());
    await waitFor(() => expect(screen.getByRole("button", { name: move })).toBeEnabled());
    expect(drainMachine).not.toHaveBeenCalled();
  });

  it.each([
    ["the machine takes work", {}, {}, "u-1"],
    ["moves are off", paused, { enabled: false }, "u-1"],
    ["moves are held", paused, { held: true }, "u-1"],
    ["the only other machine is listed already", paused, { entries: [{ runtime_id: "rt-1" }, { runtime_id: "rt-9" }] }, "u-1"],
    ["the viewer may not edit the agent", paused, {}, "u-2"],
  ])("offers no move when %s", async (_name, pause, orderPatch, owner) => {
    getAgentRuntimeOrder.mockResolvedValue({ enabled: true, held: false, entries: [], last_move: null, ...orderPatch });
    getMachineRuns.mockResolvedValue([stuck]);
    renderSection([runtime("rt-1", pause)], "rt-1", owner);
    expect(await screen.findByText(drain.stays_no_backup)).toBeInTheDocument();
    if (pause === paused && owner === "u-1") await waitFor(() => expect(getAgentRuntimeOrder).toHaveBeenCalled());
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.queryByRole("button", { name: move })).not.toBeInTheDocument();
  });

  it("says so and offers no drain when the runs are unreadable", async () => {
    getMachineRuns.mockResolvedValue(null);
    renderSection([runtime("rt-1")]);
    expect(await screen.findByText(drain.runs_failed)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: drain.drain })).not.toBeInTheDocument();
  });

  it.each([
    ["free", { running: 0, taking_work: false, elsewhere: false }, shutdown.safe],
    ["still running", { running: 2, taking_work: false, elsewhere: false }, `${shutdown.wait} 2 runs are going on this machine.`],
    ["partly paused", { running: 0, taking_work: true, elsewhere: false }, shutdown.taking_work],
    ["used by another workspace", { running: 0, taking_work: false, elsewhere: true }, shutdown.elsewhere],
    ["unreadable", null, shutdown.unknown],
  ])("tells whether a paused machine can be shut down: %s", async (_name, answer, want) => {
    getMachineShutdownState.mockResolvedValue(answer);
    renderSection([runtime("rt-1", paused)]);
    expect(await screen.findByRole("status")).toHaveTextContent(want);
  });

  it("does not call a paused machine safe when the check fails", async () => {
    getMachineShutdownState.mockRejectedValue(new Error("down"));
    renderSection([runtime("rt-1", paused)]);
    expect(await screen.findByText(shutdown.unknown)).toBeInTheDocument();
  });

  it("counts the runs of a machine that takes work, without a verdict", async () => {
    getMachineShutdownState.mockResolvedValue({ running: 1, taking_work: true, elsewhere: false });
    renderSection([runtime("rt-1")]);
    expect(await screen.findByText("1 run is going on this machine.")).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("does not ask for a machine the viewer may not edit", () => {
    renderSection([runtime("rt-1", paused)], null);
    expect(getMachineShutdownState).not.toHaveBeenCalled();
  });

  it("states the effect before it pauses the whole machine", async () => {
    renderSection([runtime("rt-1"), runtime("rt-2")]);
    fireEvent.click(screen.getByRole("button", { name: text.pause }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(text.confirm_effect);
    expect(updateRuntime).not.toHaveBeenCalled();

    fireEvent.change(within(dialog).getByLabelText(text.reason_label), { target: { value: " OS update " } });
    fireEvent.click(within(dialog).getByRole("button", { name: text.pause }));
    await waitFor(() =>
      expect(updateRuntime).toHaveBeenCalledWith("rt-1", {
        paused: true, apply_to_machine: true, pause_reason: "OS update",
      }),
    );
  });

  it("shows the reason and resumes in one click", async () => {
    renderSection([runtime("rt-1", { paused_at: "2026-12-24T00:00:00Z", pause_reason: "OS update" })]);
    expect(screen.getByText("OS update")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: text.pause })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: text.resume }));
    await waitFor(() =>
      expect(updateRuntime).toHaveBeenCalledWith("rt-1", { paused: false, apply_to_machine: true }),
    );
  });

  it("disables the button and says why when the viewer may not edit the machine", () => {
    renderSection([runtime("rt-1")], null);
    expect(screen.getByRole("button", { name: text.pause })).toBeDisabled();
    expect(screen.getByText(text.no_permission)).toBeInTheDocument();
  });

  it("opens the help by click", async () => {
    renderSection([runtime("rt-1")]);
    fireEvent.click(screen.getByRole("button", { name: text.help_label }));
    expect(await screen.findByText(text.help_running)).toBeInTheDocument();
  });
});
