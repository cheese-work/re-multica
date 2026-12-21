import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nProvider } from "@multica/core/i18n/react";
import type { DaemonMirrorSummary } from "@multica/core/runtimes";
import enRuntimes from "../../locales/en/runtimes.json";
import enSettings from "../../locales/en/settings.json";

const refetch = vi.hoisted(() => vi.fn());
const query = vi.hoisted(() => ({
  current: { data: undefined as DaemonMirrorSummary | undefined, isPending: false, isError: false },
}));
vi.mock("@tanstack/react-query", () => ({
  useQuery: () => ({ ...query.current, refetch }),
  queryOptions: <T,>(opts: T) => opts,
}));
vi.mock("@multica/core/paths", () => ({ useCurrentWorkspace: () => ({ id: "workspace-1" }) }));

import { DaemonMirrorSection } from "./daemon-mirror-section";

const PIN = "0.17.0-20261221-0830";
const m = enRuntimes.mirror;

function Wrapper({ children }: { children: ReactNode }) {
  return (
    <I18nProvider locale="en" resources={{ en: { runtimes: enRuntimes, settings: enSettings } }}>
      {children}
    </I18nProvider>
  );
}

function show(current: typeof query.current) {
  query.current = current;
  render(<DaemonMirrorSection />, { wrapper: Wrapper });
}

beforeEach(() => {
  cleanup();
  refetch.mockReset();
});

describe("DaemonMirrorSection", () => {
  it("shows the served pin, source and targets read-only", () => {
    show({
      data: { state: "serving", version: PIN, source: "example/fork", targets: ["darwin/arm64", "linux/amd64"] },
      isPending: false,
      isError: false,
    });
    expect(screen.getByText(m.title)).toBeTruthy();
    expect(screen.getByText(m.state.serving)).toBeTruthy();
    expect(screen.getByText(PIN)).toBeTruthy();
    expect(screen.getByText("example/fork")).toBeTruthy();
    expect(screen.getByText("darwin/arm64")).toBeTruthy();
    expect(screen.getByText("linux/amd64")).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
    expect(screen.queryByRole("textbox")).toBeNull();
  });

  it("tells an unset mirror apart from a failed one", () => {
    show({ data: { state: "not_configured" }, isPending: false, isError: false });
    expect(screen.getByText(m.state.not_configured)).toBeTruthy();
    expect(screen.queryByText(m.unavailable_hint)).toBeNull();
    expect(screen.queryByText(m.server_pin)).toBeNull();
  });

  it.each([
    ["an unavailable mirror", { data: { state: "unavailable" as const }, isPending: false, isError: false }],
    ["a failed request", { data: undefined, isPending: false, isError: true }],
  ])("offers Check again for %s and shows no pin", async (_, current) => {
    show(current);
    expect(screen.getByText(m.state.unavailable)).toBeTruthy();
    expect(screen.getByText(m.unavailable_hint)).toBeTruthy();
    expect(screen.queryByText(m.server_pin)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: m.check_again }));
    expect(refetch).toHaveBeenCalledOnce();
  });

  it("shows no values while checking", () => {
    show({ data: undefined, isPending: true, isError: false });
    expect(screen.queryByText(m.server_pin)).toBeNull();
    expect(screen.queryByText(m.state.serving)).toBeNull();
  });
});
