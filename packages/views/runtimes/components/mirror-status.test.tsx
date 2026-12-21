import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import type { DaemonMirrorSummary } from "@multica/core/runtimes";
import enRuntimes from "../../locales/en/runtimes.json";
import type { RuntimeMachine } from "./runtime-machines";

const query = vi.hoisted(() => ({
  current: { data: undefined as DaemonMirrorSummary | undefined, isPending: false, isError: false },
}));
vi.mock("@tanstack/react-query", () => ({
  useQuery: () => ({ ...query.current, refetch: vi.fn() }),
  queryOptions: <T,>(opts: T) => opts,
}));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "workspace-1" }));

import { MachineMirrorBadge, MachineMirrorStatus, machineMirrorStatus } from "./mirror-status";

const PIN = "0.17.0-20261221-0830";
const SERVING: DaemonMirrorSummary = { state: "serving", version: PIN, source: "example/fork", targets: [] };

function machine(over: Partial<RuntimeMachine>): RuntimeMachine {
  return {
    cliVersion: "0.17.0-20261220-2145",
    updateSource: "server",
    health: "online",
    mode: "local",
    ...over,
  } as RuntimeMachine;
}

function Wrapper({ children }: { children: ReactNode }) {
  return (
    <I18nProvider locale="en" resources={{ en: { runtimes: enRuntimes } }}>
      {children}
    </I18nProvider>
  );
}

beforeEach(() => {
  cleanup();
  query.current = { data: SERVING, isPending: false, isError: false };
});

describe("machineMirrorStatus", () => {
  it("compares only machines that update from the server", () => {
    expect(machineMirrorStatus(machine({}), SERVING)).toBe("stale");
    expect(machineMirrorStatus(machine({ updateSource: "release" }), SERVING)).toBeNull();
    expect(machineMirrorStatus(machine({ updateSource: null }), SERVING)).toBeNull();
    expect(machineMirrorStatus(machine({ mode: "cloud" }), SERVING)).toBeNull();
  });

  it("gives no verdict without a served pin", () => {
    expect(machineMirrorStatus(machine({}), { state: "unavailable" })).toBeNull();
    expect(machineMirrorStatus(machine({}), undefined)).toBeNull();
  });
});

describe("MachineMirrorStatus", () => {
  it("shows a stale machine's build against the pin, with no update action", () => {
    render(<MachineMirrorStatus machine={machine({})} />, { wrapper: Wrapper });
    expect(screen.getByText(enRuntimes.mirror.installed)).toBeTruthy();
    expect(screen.getByText("0.17.0-20261220-2145")).toBeTruthy();
    expect(screen.getByText(PIN)).toBeTruthy();
    expect(screen.getByText(enRuntimes.mirror.status.stale)).toBeTruthy();
    expect(screen.getByText(enRuntimes.mirror.stale_hint)).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("labels an offline machine's version as its last report", () => {
    render(<MachineMirrorStatus machine={machine({ health: "offline" })} />, { wrapper: Wrapper });
    expect(screen.getByText(enRuntimes.mirror.last_report)).toBeTruthy();
    expect(screen.getByText(enRuntimes.mirror.status.offline)).toBeTruthy();
    expect(screen.queryByText(enRuntimes.mirror.status.stale)).toBeNull();
  });

  it("replaces the pin with the mirror state and claims nothing when it is unavailable", () => {
    query.current = { data: { state: "unavailable" }, isPending: false, isError: false };
    render(<MachineMirrorStatus machine={machine({})} />, { wrapper: Wrapper });
    expect(screen.getByText(enRuntimes.mirror.state.unavailable)).toBeTruthy();
    expect(screen.queryByText(enRuntimes.mirror.status.stale)).toBeNull();
    expect(screen.queryByText(enRuntimes.mirror.status.up_to_date)).toBeNull();
  });

  it("renders nothing for a machine outside mirror mode", () => {
    const { container } = render(
      <MachineMirrorStatus machine={machine({ updateSource: "release" })} />,
      { wrapper: Wrapper },
    );
    expect(container.textContent).toBe("");
  });

  it("stops claiming up to date when a refresh fails, and recovers after (RC-231 review)", () => {
    const current = machine({ cliVersion: PIN });
    // A fresh element each render, as a query update re-renders the real components.
    const view = () => (
      <>
        <MachineMirrorBadge machine={current} fallback={<span>Online</span>} />
        <MachineMirrorStatus machine={current} />
      </>
    );
    const { rerender } = render(view(), { wrapper: Wrapper });
    expect(screen.getAllByText(enRuntimes.mirror.status.up_to_date)).toHaveLength(2);

    // TanStack keeps the last good pin in data when a later refetch errors.
    query.current = { data: SERVING, isPending: false, isError: true };
    rerender(view());
    expect(screen.queryAllByText(enRuntimes.mirror.status.up_to_date)).toHaveLength(0);
    // Without a verdict the list falls back to its health label.
    expect(screen.getByText("Online")).toBeTruthy();
    expect(screen.getByText(enRuntimes.mirror.state.unavailable)).toBeTruthy();

    query.current = { data: SERVING, isPending: false, isError: false };
    rerender(view());
    expect(screen.getAllByText(enRuntimes.mirror.status.up_to_date)).toHaveLength(2);
    // With a verdict the badge takes the health label's place, so the narrow column never truncates it.
    expect(screen.queryByText("Online")).toBeNull();
  });
});
