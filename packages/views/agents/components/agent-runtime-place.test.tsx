// @vitest-environment jsdom

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { runtimePlace, type RuntimeOrder } from "@multica/core/agents/runtime-order";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { renderWithI18n } from "../../test/i18n";

const api = vi.hoisted(() => ({ getAgentRuntimeOrder: vi.fn() }));
vi.mock("@multica/core/api", () => ({ api }));
vi.mock("./inspector/runtime-picker", () => ({
  RuntimePicker: ({ canEdit, onChange }: { canEdit?: boolean; onChange: (id: string) => void }) => (
    <button disabled={!canEdit} onClick={() => onChange("rt-b")}>pick</button>
  ),
}));

import {
  AgentRuntimePicker, RuntimePlaceNote, RuntimeSettingsNote, runtimeLabel, runtimeNames, useDescribeRuntimePlace,
} from "./agent-runtime-place";

const agent = { id: "agent-1", workspace_id: "ws-1", runtime_id: "rt-a" } as Agent;
const runtimes = ["a", "b", "c"].map((id) => ({
  id: `rt-${id}`, name: `box-${id}`, device_info: `box-${id}`, daemon_id: `d-${id}`,
  runtime_mode: "local", provider: "claude", status: "online", metadata: {},
})) as unknown as AgentRuntime[];

const entry = (id: string, blocked = "") => ({
  runtime_id: id, model: "", thinking_level: "", service_tier: "", custom_args: [], blocked, since: "",
});
const order = (over: Partial<RuntimeOrder> = {}): RuntimeOrder => ({
  enabled: true,
  held: false,
  entries: [entry("rt-a"), entry("rt-b", "offline"), entry("rt-c")],
  last_move: { from_runtime_id: "rt-b", to_runtime_id: "rt-a", reason: "offline", applied: true, created_at: "" },
  ...over,
});

const show = (node: React.ReactNode) =>
  renderWithI18n(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      {node}
    </QueryClientProvider>,
  );

beforeEach(() => api.getAgentRuntimeOrder.mockReset());
afterEach(cleanup);

describe("runtimePlace", () => {
  it("names the next runtime that can take work and where the agent came from", () => {
    expect(runtimePlace(order(), "rt-a")).toEqual({ hasBackup: true, nextId: "rt-c", backupId: "rt-c", movedFromId: "rt-b" });
  });

  // The server takes the first usable entry from the top when the current one fails.
  it("names a recovered runtime above the current one as next", () => {
    const two = order({ entries: [entry("rt-a"), entry("rt-b")] });
    expect(runtimePlace(two, "rt-b")).toMatchObject({ nextId: "rt-a", backupId: "rt-a" });
    const three = order({ entries: [entry("rt-a"), entry("rt-b"), entry("rt-c")] });
    expect(runtimePlace(three, "rt-b")).toMatchObject({ nextId: "rt-a" });
  });

  it("promises no move while held, and reports no move made by hand", () => {
    const held = order({
      held: true,
      last_move: { from_runtime_id: "rt-b", to_runtime_id: "rt-a", reason: "manual", applied: true, created_at: "" },
    });
    expect(runtimePlace(held, "rt-a")).toEqual({ hasBackup: true, nextId: null, backupId: "rt-c", movedFromId: null });
  });
});

describe("RuntimePlaceNote", () => {
  it("says next and moved where there is no Where it runs section", async () => {
    api.getAgentRuntimeOrder.mockResolvedValue(order());
    show(<RuntimePlaceNote agent={agent} runtimes={runtimes} canManage detail />);
    expect(await screen.findByText("Next backup: Claude · box-c")).toBeInTheDocument();
    expect(screen.getByText("Moved here from Claude · box-b.")).toBeInTheDocument();
  });

  it("says nothing for an agent with no order, and reads nothing without rights", async () => {
    api.getAgentRuntimeOrder.mockResolvedValue(order({ entries: [], last_move: null }));
    const { container } = show(<RuntimePlaceNote agent={agent} runtimes={runtimes} canManage />);
    await waitFor(() => expect(api.getAgentRuntimeOrder).toHaveBeenCalled());
    expect(container).toHaveTextContent("");
    api.getAgentRuntimeOrder.mockClear();
    show(<RuntimePlaceNote agent={agent} runtimes={runtimes} canManage={false} />);
    expect(api.getAgentRuntimeOrder).not.toHaveBeenCalled();
  });
});

describe("RuntimeSettingsNote", () => {
  it("speaks only for an order with more than one entry", async () => {
    api.getAgentRuntimeOrder.mockResolvedValue(order({ entries: [entry("rt-a")] }));
    const one = show(<RuntimeSettingsNote agent={agent} canManage />);
    await waitFor(() => expect(api.getAgentRuntimeOrder).toHaveBeenCalled());
    expect(one.container).toHaveTextContent("");
    cleanup();
    api.getAgentRuntimeOrder.mockResolvedValue(order());
    show(<RuntimeSettingsNote agent={agent} canManage />);
    expect(await screen.findByText("For the current runtime")).toBeInTheDocument();
  });
});

describe("AgentRuntimePicker", () => {
  const pick = async (
    current: RuntimeOrder,
    customArgs: string[] = [],
    targetProvider = "claude",
  ) => {
    api.getAgentRuntimeOrder.mockResolvedValue(current);
    const onChange = vi.fn();
    const choices = runtimes.map((runtime) =>
      runtime.id === "rt-b" ? { ...runtime, provider: targetProvider } : runtime,
    );
    show(<AgentRuntimePicker agent={{ ...agent, custom_args: customArgs }} canEdit runtimes={choices} members={[]} currentUserId={null} onChange={onChange} />);
    const button = screen.getByRole("button", { name: "pick" });
    await waitFor(() => expect(button).toBeEnabled());
    fireEvent.click(button);
    return onChange;
  };

  it("asks before a change that would hold automatic moves", async () => {
    const onChange = await pick(order());
    expect(onChange).not.toHaveBeenCalled();
    fireEvent.click(await screen.findByRole("button", { name: "Change runtime" }));
    expect(onChange).toHaveBeenCalledWith("rt-b");
  });

  it("changes at once when the agent has no order", async () => {
    const onChange = await pick(order({ entries: [] }));
    expect(onChange).toHaveBeenCalledWith("rt-b");
  });

  it("lists the saved arguments as supplied to the settings, including masks", async () => {
    const current = order({
      entries: [entry("rt-a"), { ...entry("rt-b"), custom_args: ["--backup-only"] }],
    });
    const customArgs = ["--token", "****", "--label", "<sample> with spaces", "--label"];
    await pick(current, customArgs, "codex");
    const dialog = await screen.findByRole("alertdialog");
    const items = within(dialog).getAllByRole("listitem");
    expect(items.map((item) => item.textContent)).toEqual(customArgs);
    expect(dialog).not.toHaveTextContent("--backup-only");
  });

  it("focuses Cancel when opening the provider switch dialog with saved arguments", async () => {
    await pick(order({ entries: [] }), ["--verbose"], "codex");
    const dialog = await screen.findByRole("alertdialog");
    const cancel = within(dialog).getByRole("button", { name: "Cancel" });
    await waitFor(() => expect(cancel).toHaveFocus());
  });

  it("keeps arguments out of the runtime picker for viewers who cannot change it", () => {
    show(
      <AgentRuntimePicker
        agent={{ ...agent, custom_args: ["--sample"] }}
        canEdit={false}
        runtimes={runtimes}
        members={[]}
        currentUserId={null}
        onChange={vi.fn()}
      />,
    );
    const button = screen.getByRole("button", { name: "pick" });
    expect(button).toBeDisabled();
    fireEvent.click(button);
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(screen.queryByText("--sample")).not.toBeInTheDocument();
    expect(api.getAgentRuntimeOrder).not.toHaveBeenCalled();
  });

  it.each([
    ["Switch and keep", ["rt-b"]],
    ["Switch and clear", ["rt-b", []]],
    ["Cancel", null],
  ] as const)("waits for %s when moving to a different provider with custom arguments", async (choice, args) => {
    const onChange = await pick(order({ entries: [] }), ["--token", "****"], "codex");
    expect(onChange).not.toHaveBeenCalled();
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("may not work");
    fireEvent.click(screen.getByRole("button", { name: choice }));
    expect(onChange.mock.calls).toEqual(args ? [args] : []);
  });

  it("shows both effects when the change would also hold automatic moves", async () => {
    await pick(order(), ["--verbose"], "codex");
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("may not work");
    expect(dialog).toHaveTextContent("Automatic moves stop");
  });

  it("keeps arguments on a same-provider move without a compatibility prompt", async () => {
    const onChange = await pick(order({ entries: [] }), ["--verbose"]);
    expect(onChange).toHaveBeenCalledWith("rt-b");
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });
});

describe("agent list rows", () => {
  function Row({ listed, quiet }: { listed?: RuntimeOrder; quiet?: boolean }) {
    const names = runtimeNames(runtimes);
    const place = useDescribeRuntimePlace()({ ...agent, runtime_order: listed }, names, quiet);
    return <p>{place ? place.note : "nothing"}</p>;
  }
  const cases: [string, RuntimeOrder | undefined, string][] = [
    ["a backup", order({ last_move: null }), "Next: Claude · box-c"],
    ["a move", order(), "Moved from Claude · box-b · Next: Claude · box-c"],
    ["a hold", order({ held: true, last_move: null }), "Held · Backup: Claude · box-c"],
    ["no order", order({ entries: [], last_move: null }), "No backup"],
    ["moves off", order({ enabled: false, last_move: null }), "Backup off"],
    ["no usable backup", order({ entries: [entry("rt-a"), entry("rt-b", "offline")], last_move: null }), "Backup not ready"],
    ["an order not sent", undefined, "nothing"],
  ];

  it.each(cases)("says %s", (_, listed, text) => {
    show(<Row listed={listed} />);
    expect(screen.getByText(text)).toBeInTheDocument();
  });

  it("stays quiet outside the list for an agent with no backup", () => {
    show(<Row listed={order({ entries: [], last_move: null })} quiet />);
    expect(screen.getByText("nothing")).toBeInTheDocument();
  });
});

describe("runtime names on one machine", () => {
  const tools = ["claude", "codex"].map((provider) => ({
    ...runtimes[0], id: `rt-${provider}`, provider,
  })) as AgentRuntime[];

  it("names the tool, and the machine only when there is another one", () => {
    expect(runtimeLabel(runtimeNames(tools), "rt-codex")).toBe("Codex");
    expect(runtimeLabel(runtimeNames([...tools, runtimes[1]!]), "rt-codex")).toBe("Codex · box-a");
  });

  it("names a backup on the same machine by its tool alone", () => {
    function Row() {
      const listed = order({ entries: [entry("rt-claude"), entry("rt-codex")], last_move: null });
      const place = useDescribeRuntimePlace()(
        { ...agent, runtime_id: "rt-claude", runtime_order: listed }, runtimeNames(tools));
      return <p>{place?.note}</p>;
    }
    show(<Row />);
    expect(screen.getByText("Next: Codex")).toBeInTheDocument();
  });
});
