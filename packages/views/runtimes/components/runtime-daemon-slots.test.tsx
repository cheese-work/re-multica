// @vitest-environment jsdom

import { describe, it, expect, vi, beforeEach } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { toast } from "sonner";
import type { AgentRuntime } from "@multica/core/types";
import { I18nProvider } from "@multica/core/i18n/react";
import enRuntimes from "../../locales/en/runtimes.json";
import { RuntimeConcurrencyField } from "./runtime-concurrency-field";
import { DaemonSlotsCell } from "./runtime-daemon-slots";

const mockUpdateRuntime = vi.hoisted(() => vi.fn());

vi.mock("@multica/core/hooks", () => ({
  useWorkspaceId: () => "ws-1",
}));

vi.mock("@multica/core/api", async (importOriginal) => ({
  ...await importOriginal<typeof import("@multica/core/api")>(),
  api: {
    updateRuntime: (...args: unknown[]) => mockUpdateRuntime(...args),
  },
}));

vi.mock("sonner", () => ({
  toast: { error: vi.fn(), success: vi.fn() },
}));

function makeRuntime(
  slots: AgentRuntime["daemon_slots"],
  cap: number | null = null,
): AgentRuntime {
  return {
    id: "rt-1",
    workspace_id: "ws-1",
    daemon_id: "daemon-1",
    name: "Claude",
    runtime_mode: "local",
    provider: "claude",
    launch_header: "",
    status: "online",
    device_info: "",
    metadata: {},
    owner_id: "user-me",
    visibility: "private",
    shared_with: [],
    max_concurrent_tasks: cap,
    daemon_slots: slots,
    last_seen_at: null,
    created_at: "",
    updated_at: "",
  };
}

function renderUI(node: React.ReactNode) {
  const qc = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  return render(node, { wrapper: ({ children }) => (
    <I18nProvider locale="en" resources={{ en: { runtimes: enRuntimes } }}>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </I18nProvider>
  ) });
}

const field = (runtime: AgentRuntime, canEdit = true) =>
  renderUI(<RuntimeConcurrencyField runtime={runtime} canEdit={canEdit} target="daemon" />);
const input = () => screen.getByLabelText("Daemon concurrency") as HTMLInputElement;

describe("RuntimeConcurrencyField for a daemon", () => {
  beforeEach(() => {
    mockUpdateRuntime.mockReset();
    vi.mocked(toast.error).mockClear();
    mockUpdateRuntime.mockResolvedValue(makeRuntime(undefined));
  });

  it("keeps an offline slot draft until the daemon has reconnected and reported its limit", async () => {
    const daemon = (runtime: AgentRuntime) => <RuntimeConcurrencyField runtime={runtime} canEdit target="daemon" allowOfflineDraft />;
    const offline = { ...makeRuntime(undefined), status: "offline" } as AgentRuntime;
    const { rerender } = renderUI(daemon(offline));
    const edit = screen.getByLabelText("Edit slots");
    const save = screen.getByRole("button", { name: "Save" });
    fireEvent.change(edit, { target: { value: "20" } });
    fireEvent.keyDown(edit, { key: "Enter" });
    expect(save).toBeDisabled();
    expect(mockUpdateRuntime).not.toHaveBeenCalled();

    rerender(daemon(makeRuntime(undefined)));
    expect(save).toBeDisabled();
    rerender(daemon(makeRuntime({ active: 0, max: 10 })));
    expect(edit).toHaveValue(20);
    fireEvent.click(save);
    await waitFor(() =>
      expect(mockUpdateRuntime).toHaveBeenCalledExactlyOnceWith("rt-1", { daemon_max_concurrent_tasks: 20 }),
    );
  });

  it("shows use and accepts the daemon maximum", async () => {
    field(makeRuntime({ active: 2, max: 10 }));
    expect(screen.getByText("2 / 10 tasks running on this machine")).toBeTruthy();
    fireEvent.change(input(), { target: { value: "100" } });
    fireEvent.keyDown(input(), { key: "Enter" });
    await waitFor(() =>
      expect(mockUpdateRuntime).toHaveBeenCalledWith("rt-1", { daemon_max_concurrent_tasks: 100 }),
    );
  });

  it("reverts empty and out-of-range values without saving", () => {
    field(makeRuntime({ active: 0, max: 10 }));
    for (const value of ["", "0", "101", "1.5"]) {
      fireEvent.change(input(), { target: { value } });
      fireEvent.blur(input());
      expect(input().value).toBe("10");
    }
    expect(mockUpdateRuntime).not.toHaveBeenCalled();
  });

  it("restores the limit and reports a rejected save", async () => {
    mockUpdateRuntime.mockRejectedValue(new Error("no single online daemon"));
    field(makeRuntime({ active: 0, max: 10 }));
    fireEvent.change(input(), { target: { value: "20" } });
    fireEvent.blur(input());
    await waitFor(() => expect(toast.error).toHaveBeenCalledExactlyOnceWith("no single online daemon"));
    expect(input().value).toBe("10");
  });

  it("shows a change the daemon has not applied yet", () => {
    field(makeRuntime({ active: 0, max: 10, pending_max: 24 }));
    expect(input().value).toBe("24");
    expect(screen.getByText("Waiting for the daemon to apply 24.")).toBeTruthy();
  });

  it("is read-only without edit permission", () => {
    field(makeRuntime({ active: 1, max: 10 }), false);
    expect(screen.queryByLabelText("Daemon concurrency")).toBeNull();
    expect(screen.getByText("1 / 10 tasks running on this machine")).toBeTruthy();
  });
});

describe("DaemonSlotsCell", () => {
  it("shows use against the limit and flags a higher runtime cap", () => {
    renderUI(<DaemonSlotsCell runtime={makeRuntime({ active: 2, max: 10 }, 16)} />);
    expect(screen.getByText("2 / 10")).toBeTruthy();
    expect(screen.getByRole("img", { name: /Runtime concurrency \(16\) exceeds daemon concurrency \(10\)/ })).toBeTruthy();
  });

  it("has no warning within the limit", () => {
    renderUI(<DaemonSlotsCell runtime={makeRuntime({ active: 0, max: 10 }, 4)} />);
    expect(screen.queryByRole("img")).toBeNull();
  });
});
