// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "@multica/core/i18n/react";
import type { AgentRuntime } from "@multica/core/types";
import enRuntimes from "../../locales/en/runtimes.json";
import { MachinePauseSection } from "./machine-pause-section";

const updateRuntime = vi.hoisted(() => vi.fn());
vi.mock("@multica/core/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/api")>()),
  api: { updateRuntime },
}));

const text = enRuntimes.machine.pause;

function runtime(id: string, pause: Partial<AgentRuntime> = {}): AgentRuntime {
  return {
    id, workspace_id: "ws-1", daemon_id: "d-1", name: id, runtime_mode: "local", provider: "claude",
    launch_header: "", status: "online", device_info: "", metadata: {}, owner_id: "u-1",
    visibility: "private", last_seen_at: null, created_at: "", updated_at: "", ...pause,
  };
}

function renderSection(runtimes: AgentRuntime[], editableRuntimeId: string | null = "rt-1") {
  return render(
    <I18nProvider locale="en" resources={{ en: { runtimes: enRuntimes } }}>
      <QueryClientProvider client={new QueryClient()}>
        <MachinePauseSection wsId="ws-1" machineName="Studio" runtimes={runtimes} editableRuntimeId={editableRuntimeId} />
      </QueryClientProvider>
    </I18nProvider>,
  );
}

describe("MachinePauseSection", () => {
  beforeEach(() => updateRuntime.mockReset().mockResolvedValue({}));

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
