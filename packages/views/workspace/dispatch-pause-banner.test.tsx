import { act, fireEvent, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { renderWithI18n } from "../test/i18n";
import { DispatchPauseSection, pauseEnd } from "../settings/components/dispatch-pause-section";
import { DispatchPauseBanner } from "./dispatch-pause-banner";

const state = vi.hoisted(() => ({
  role: "admin",
  settings: {} as Record<string, unknown>,
  write: vi.fn(),
}));
const toastError = vi.hoisted(() => vi.fn());

vi.mock("sonner", () => ({ toast: { error: toastError } }));
vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "ws", settings: state.settings }),
}));
vi.mock("@multica/core/permissions", () => ({ useCurrentMember: () => ({ role: state.role }) }));
vi.mock("@multica/core/workspace/dispatch-pause", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/workspace/dispatch-pause")>()),
  useSetDispatchPause: () => ({ mutateAsync: state.write, isPending: false }),
}));

const workspace = () => ({ id: "ws", settings: state.settings }) as never;

beforeEach(() => {
  state.role = "admin";
  state.settings = { dispatch: { paused: true, paused_reason: "Fixing <b>CI</b>" } };
  state.write.mockReset().mockResolvedValue({});
});
afterEach(() => vi.useRealTimers());

describe("DispatchPauseBanner", () => {
  it("shows the reason as plain text and lets an admin resume", () => {
    renderWithI18n(<DispatchPauseBanner />);
    expect(screen.getByRole("status")).toHaveTextContent("Reason: Fixing <b>CI</b>");
    fireEvent.click(screen.getByRole("button", { name: "Resume" }));
    expect(state.write).toHaveBeenCalledWith(null);
  });

  it("is read-only for a member", () => {
    state.role = "member";
    renderWithI18n(<DispatchPauseBanner />);
    expect(screen.getByRole("status")).toBeInTheDocument();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("disappears when the pause expires", () => {
    vi.useFakeTimers();
    state.settings = { dispatch: { paused: true, paused_until: new Date(Date.now() + 1000).toISOString() } };
    renderWithI18n(<DispatchPauseBanner />);
    expect(screen.getByRole("status")).toBeInTheDocument();
    act(() => void vi.advanceTimersByTime(1000));
    expect(screen.queryByRole("status")).toBeNull();
  });
});

describe("DispatchPauseSection", () => {
  it("is hidden from a member until runs are paused", () => {
    state.settings = {};
    const { container } = renderWithI18n(<DispatchPauseSection workspace={workspace()} canManage={false} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("keeps the input and toasts when pausing fails", async () => {
    state.settings = {};
    state.write.mockRejectedValue(new Error("nope"));
    renderWithI18n(<DispatchPauseSection workspace={workspace()} canManage />);
    const input = screen.getByRole("textbox", { name: "Reason (optional)" });
    fireEvent.change(input, { target: { value: "why" } });
    await act(async () => void fireEvent.click(screen.getByRole("button", { name: "Pause" })));
    expect(state.write).toHaveBeenCalledWith({ reason: "why", until: null });
    expect(toastError).toHaveBeenCalledWith("nope");
    expect(input).toHaveValue("why");
  });

  it("computes the end choices in local time", () => {
    const now = new Date(2030, 0, 31, 22, 30);
    expect(pauseEnd("resume", now)).toBeNull();
    expect(pauseEnd("4h", now)).toEqual(new Date(2030, 1, 1, 2, 30));
    expect(pauseEnd("tomorrow", now)).toEqual(new Date(2030, 1, 1, 9));
  });
});
