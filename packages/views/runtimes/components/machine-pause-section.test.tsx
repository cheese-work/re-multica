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
    { id: "a-2", name: "Build engineer", runtime_id: "rt-1", owner_id: agentOwner, model: "model-x" },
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
    expect(rows[0]).toHaveTextContent(drain.finishing);
    expect(rows[1]).toHaveTextContent(drain.no_issue);
    expect(rows[1]).toHaveTextContent(drain.finishing);
    expect(rows[2]).toHaveTextContent(drain.finishing);
    expect(screen.getByText(drain.stays_no_backup)).toBeInTheDocument();
    expect(rows[3]).toHaveTextContent("Moved to maple-01");
    expect(rows[4]).toHaveTextContent("Moving to maple-01");
    expect(screen.getByText(drain.stays_cannot_steer)).toBeInTheDocument();
    expect(rows[5]).toHaveTextContent(drain.finished);
    expect(screen.getByText(drain.stays_project_folder)).toBeInTheDocument();
    // Nothing more can move, so there is nothing left to drain.
    expect(screen.queryByRole("button", { name: drain.drain })).not.toBeInTheDocument();
  });

  it("offers to drain a paused machine while a run can still move", async () => {
    getMachineRuns.mockResolvedValue([run()]);
    renderSection([runtime("rt-1", paused)]);
    expect(await screen.findByRole("button", { name: drain.drain })).toBeEnabled();
  });

  const stuck = run({ backup_runtime_id: null, stays_reason: "no_backup" });
  const move = /^Move it to maple-01/;

  it("gives the agent a backup and moves only that run, in one click", async () => {
    getMachineRuns.mockResolvedValue([stuck]);
    renderSection([runtime("rt-1", paused)]);
    const button = await screen.findByRole("button", { name: move });
    expect(button).toHaveAccessibleDescription(drain.move_effect);
    fireEvent.click(button);
    await waitFor(() => expect(drainMachine).toHaveBeenCalledWith("rt-1", "t-1"));
    expect(updateAgentRuntimeOrder).toHaveBeenCalledWith("a-1", [
      expect.objectContaining({ runtime_id: "rt-1", model: "model-x", custom_args: ["--flag"], keep_settings: true }),
      expect.objectContaining({ runtime_id: "rt-9", model: "model-x", custom_args: [] }),
    ]);
  });

  it("labels missing-backup and settled runs as separate lists", async () => {
    getMachineRuns.mockResolvedValue([
      stuck,
      run({ task_id: "t-2", state: "moved", stays_reason: "no_backup" }),
    ]);
    renderSection([runtime("rt-1", paused)]);
    const missing = await screen.findByRole("list", { name: drain.stays_no_backup });
    const settled = screen.getByRole("list", { name: "With a backup or settled" });
    expect(screen.getAllByRole("list")).toHaveLength(2);
    expect(within(missing).getAllByRole("listitem")).toHaveLength(1);
    expect(within(missing).getByText(drain.finishing)).toBeInTheDocument();
    expect(within(settled).getAllByRole("listitem")).toHaveLength(1);
    expect(within(settled).getByText("Moved to maple-01")).toBeInTheDocument();
    expect(screen.getByText("1 run")).toBeInTheDocument();
  });

  it("keeps one-off stay reasons in their rows and names shared reasons once", async () => {
    getMachineRuns.mockResolvedValue([
      run({ task_id: "t-1", stays_reason: "project_folder" }),
      run({ task_id: "t-2", stays_reason: "no_access" }),
      run({ task_id: "t-3", stays_reason: "no_access" }),
    ]);
    renderSection([runtime("rt-1", paused)]);
    const other = await screen.findByRole("list", { name: "Other runs staying here" });
    expect(within(within(other).getByRole("listitem")).getByText(drain.stays_project_folder)).toBeInTheDocument();
    expect(within(screen.getByRole("list", { name: drain.stays_no_access })).getAllByRole("listitem")).toHaveLength(2);
    expect(screen.getAllByText(drain.stays_no_access)).toHaveLength(1);
  });

  it("groups missing backups and retains distinct Move actions through Move and Drain", async () => {
    const second = { ...stuck, task_id: "t-2", agent_id: "a-2", issue_number: 119, issue_title: "Check the preview" };
    const third = { ...second, task_id: "t-3", issue_number: 120, issue_title: "Check the logs" };
    const ready = run({ task_id: "t-4", issue_number: 121 });
    getMachineRuns.mockResolvedValue([ready, stuck, second, third]);
    renderSection([runtime("rt-1", paused)]);
    await screen.findByRole("link", { name: "ORC-120 Check the logs" });
    expect(screen.getAllByRole("listitem")).toHaveLength(4);
    expect(screen.getAllByRole("listitem")[0]).toHaveTextContent("ORC-118");
    expect(screen.getByText("3 runs affected")).toBeInTheDocument();
    const rowFor = (issue: string) => screen.getByRole("link", { name: new RegExp(`^${issue}`) }).closest("li")!;
    expect(await within(rowFor("ORC-119")).findByRole("button", { name: /Move.*ORC-119/ })).toBeEnabled();
    expect(within(rowFor("ORC-120")).getByRole("button", { name: /Move/ })).toBeEnabled();
    expect(screen.getAllByRole("link", { name: /Backup settings/ })).toHaveLength(2);
    expect(within(rowFor("ORC-119")).getByRole("link", { name: /Backup settings/ }))
      .toHaveAttribute("href", "/acme/agents/a-2?view=runtime_order");

    getMachineRuns.mockResolvedValue([{ ...stuck, state: "moving" }, second, third, ready]);
    fireEvent.click(within(rowFor("ORC-118")).getByRole("button", { name: /Move/ }));
    await screen.findByText("2 runs affected");
    expect(drainMachine).toHaveBeenCalledWith("rt-1", "t-1");
    const explanation = within(rowFor("ORC-119")).getByRole("button", { name: /Move/ }).getAttribute("aria-describedby");
    expect(explanation).toBeTruthy();
    expect(screen.getAllByText(drain.move_effect)).toHaveLength(1);
    expect(within(rowFor("ORC-119")).getByRole("button", { name: /Move/ })).toHaveAccessibleDescription(drain.move_effect);
    expect(within(rowFor("ORC-120")).getByRole("button", { name: /Move/ })).toHaveAttribute("aria-describedby", explanation);

    getMachineRuns.mockResolvedValue([{ ...stuck, state: "moved" }, second, third, { ...ready, state: "moving" }]);
    fireEvent.click(screen.getByRole("button", { name: drain.drain }));
    await screen.findByText("Moved to another machine");
    expect(drainMachine).toHaveBeenCalledWith("rt-1", undefined);
    expect(screen.getByText("2 runs affected")).toBeInTheDocument();
    expect(screen.getAllByText(drain.move_effect)).toHaveLength(1);
    expect(within(rowFor("ORC-119")).getByRole("button", { name: /Move/ })).toHaveAttribute("aria-describedby", explanation);
    expect(within(rowFor("ORC-120")).getByRole("button", { name: /Move/ })).toHaveAttribute("aria-describedby", explanation);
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
    if (owner === "u-2") expect(screen.queryByRole("link", { name: /Backup settings/ })).not.toBeInTheDocument();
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
