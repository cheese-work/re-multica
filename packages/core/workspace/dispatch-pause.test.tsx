// @vitest-environment jsdom
import type { ReactNode } from "react";
import { act, renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Workspace } from "../types";
import { parseDispatchPause, useDispatchPause, useSetDispatchPause, withDispatchPause } from "./dispatch-pause";
import { workspaceKeys } from "./queries";

const api = vi.hoisted(() => ({ listWorkspaces: vi.fn(), updateWorkspace: vi.fn() }));
vi.mock("../api", () => ({ api }));

const NOW = Date.parse("2030-01-01T00:00:00Z");
const paused = (extra: Record<string, unknown> = {}) => ({ dispatch: { paused: true, ...extra } });

afterEach(() => {
  vi.useRealTimers();
});

describe("parseDispatchPause", () => {
  it("reads an open-ended and a timed pause", () => {
    expect(parseDispatchPause(paused(), NOW)).toEqual({ reason: "", until: null });
    expect(parseDispatchPause(paused({ paused_reason: "why", paused_until: "2030-01-01T07:00:00+07:00" }), NOW - 1)).toEqual({
      reason: "why",
      until: new Date(NOW),
    });
  });

  it.each([
    undefined,
    null,
    "x",
    {},
    { dispatch: null },
    { dispatch: "paused" },
    { dispatch: [] },
    { dispatch: { paused: "true" } },
    paused({ paused_until: "soon" }),
    paused({ paused_until: 5 }),
    paused({ paused_until: "2030-01-01T00:00:00Z" }),
  ])("reads %j as not paused", (settings) => {
    expect(parseDispatchPause(settings, NOW)).toBeNull();
  });
});

describe("withDispatchPause", () => {
  const settings = { other: 1, dispatch: { wip_cap: 2, paused: true, paused_reason: "old", paused_until: "x" } };

  it("changes only the pause keys", () => {
    expect(withDispatchPause(settings, { reason: "  " })).toEqual({ other: 1, dispatch: { wip_cap: 2, paused: true } });
    expect(withDispatchPause(settings, null)).toEqual({ other: 1, dispatch: { wip_cap: 2 } });
  });

  it("drops an emptied dispatch object", () => {
    expect(withDispatchPause({ other: 1, ...paused() }, null)).toEqual({ other: 1 });
  });
});

describe("useDispatchPause", () => {
  it("ends by itself", () => {
    vi.useFakeTimers({ now: NOW });
    const settings = paused({ paused_until: new Date(NOW + 1000).toISOString() });
    const { result } = renderHook(() => useDispatchPause(settings));
    expect(result.current).not.toBeNull();
    act(() => void vi.advanceTimersByTime(1000));
    expect(result.current).toBeNull();
  });
});

describe("useSetDispatchPause", () => {
  it("merges onto the server's settings, not the stale cache", async () => {
    const qc = new QueryClient();
    qc.setQueryData(workspaceKeys.list(), [{ id: "ws", settings: {} }]);
    api.listWorkspaces.mockResolvedValue([
      { id: "ws", settings: { added_elsewhere: true, dispatch: { run_cap_7d: 3 } } },
    ]);
    api.updateWorkspace.mockImplementation(async (id: string, data: { settings: unknown }) => ({ id, settings: data.settings }));
    const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
    const { result } = renderHook(() => useSetDispatchPause("ws"), { wrapper });

    await act(async () => void (await result.current.mutateAsync({ reason: "why" })));

    const settings = { added_elsewhere: true, dispatch: { run_cap_7d: 3, paused: true, paused_reason: "why" } };
    expect(api.updateWorkspace).toHaveBeenCalledWith("ws", { settings });
    expect(qc.getQueryData<Workspace[]>(workspaceKeys.list())?.[0]?.settings).toEqual(settings);
  });
});
