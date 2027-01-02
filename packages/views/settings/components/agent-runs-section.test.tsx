import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { I18nProvider } from "@multica/core/i18n/react";
import { api } from "@multica/core/api";
import { getPasskey, isPasskeyPromptDismissed } from "../../auth/passkey";
import enCommon from "../../locales/en/common.json";
import enSettings from "../../locales/en/settings.json";
import { pauseEnd } from "./dispatch-pause-fields";
import { AgentRunsSection } from "./agent-runs-section";

vi.mock("@multica/core/api", () => ({
  api: { getWorkspaceStop: vi.fn(), beginWorkspaceStop: vi.fn(), confirmWorkspaceStop: vi.fn(),
    listWorkspaces: vi.fn(), updateWorkspace: vi.fn() },
  errorCode: () => undefined,
}));
vi.mock("../../auth/passkey", () => ({
  getPasskey: vi.fn(),
  isPasskeyPromptDismissed: vi.fn(),
  passkeysUsable: () => true,
}));

const copy = enSettings.workspace_stop;
const runsCopy = enSettings.agent_runs;
const run = { id: "run-1", title: "Prepare issue summary", agent: "Ada" };
const workspace = { id: "ws-1" };
const queryKey = ["workspace-stop", workspace.id, "viewer", true];

function show(canManage = true, client = new QueryClient(), settings: Record<string, unknown> = {}) {
  render(
    <QueryClientProvider client={client}>
      <I18nProvider locale="en" resources={{ en: { settings: enSettings, common: enCommon } }}>
        <AgentRunsSection workspace={{ ...workspace, settings }} viewerId="viewer" canManage={canManage} />
      </I18nProvider>
    </QueryClientProvider>,
  );
  return client;
}

beforeEach(() => {
  vi.resetAllMocks();
  vi.mocked(isPasskeyPromptDismissed).mockReturnValue(false);
});
afterEach(cleanup);

describe("Workspace Stop", () => {
  it("offers one neutral entry point and keeps the pause form collapsed", async () => {
    vi.mocked(api.getWorkspaceStop).mockResolvedValue({ stopped: false, revision: 4, runs: [] });
    show();

    const opener = await screen.findByRole("button", { name: runsCopy.open });
    expect(screen.queryByRole("textbox")).toBeNull();
    await userEvent.setup().click(opener);
    expect(await screen.findByRole("radio", { name: /Pause automatic runs/ })).toHaveFocus();
  });

  it("shows members the active status and hides actions and run names", async () => {
    vi.mocked(api.getWorkspaceStop).mockResolvedValue({ stopped: true, revision: 3, runs: [run] });
    show(false);

    expect(await screen.findByText(runsCopy.stopped)).toBeVisible();
    expect(screen.getByText(copy.read_only)).toBeVisible();
    expect(screen.queryByRole("button")).toBeNull();
    expect(screen.queryByText(run.title)).toBeNull();
    expect(screen.queryByText(copy.ending)).toBeNull();
  });

  it("reads the current status when Workspace settings reopens", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
    const read = vi.mocked(api.getWorkspaceStop)
      .mockResolvedValueOnce({ stopped: false, revision: 4, runs: [] })
      .mockResolvedValueOnce({ stopped: true, revision: 5, runs: [run] });
    show(true, client);
    expect(await screen.findByText(runsCopy.running)).toBeVisible();

    cleanup();
    show(true, client);

    expect(await screen.findByText(runsCopy.stopped)).toBeVisible();
    expect(read).toHaveBeenCalledTimes(2);
  });

  it("uses a passkey for both directions and refreshes the state and ending runs", async () => {
    const read = vi.mocked(api.getWorkspaceStop);
    read.mockResolvedValueOnce({ stopped: false, revision: 4, runs: [] })
      .mockResolvedValueOnce({ stopped: true, revision: 5, runs: [run] })
      .mockResolvedValueOnce({ stopped: false, revision: 6, runs: [] });
    const options = { challenge: "challenge" };
    vi.mocked(api.beginWorkspaceStop).mockResolvedValue({ ceremony: "ceremony", options, expires_in: 60 });
    vi.mocked(getPasskey).mockResolvedValue({ id: "passkey" });
    const save = vi.mocked(api.confirmWorkspaceStop);
    save.mockResolvedValueOnce({ stopped: true, revision: 5 })
      .mockResolvedValueOnce({ stopped: false, revision: 6 });
    show();

    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: runsCopy.open }));
    await user.click(await screen.findByRole("radio", { name: /Stop everything/ }));
    await user.click(screen.getByRole("button", { name: runsCopy.stop_confirm }));
    expect(await screen.findByText(run.title)).toBeVisible();

    await user.click(await screen.findByRole("button", { name: runsCopy.allow }));
    const restore = within(screen.getByRole("region", { name: runsCopy.open })).getByRole("button", { name: runsCopy.allow });
    await user.click(restore);
    expect(await screen.findByText(runsCopy.running)).toBeVisible();
    expect(screen.queryByText(run.title)).toBeNull();

    for (const [call, intent] of [[1, { stopped: true, revision: 4 }], [2, { stopped: false, revision: 5 }]] as const) {
      expect(api.beginWorkspaceStop).toHaveBeenNthCalledWith(call, workspace.id, intent);
      expect(getPasskey).toHaveBeenNthCalledWith(call, options);
      expect(save).toHaveBeenNthCalledWith(call, workspace.id, intent, {
        method: "passkey", ceremony: "ceremony", credential: { id: "passkey" },
      });
    }
  });

  it("returns focus to the action when the owner cancels before the passkey prompt", async () => {
    vi.mocked(api.getWorkspaceStop).mockResolvedValue({ stopped: false, revision: 4, runs: [] });
    show();
    const user = userEvent.setup();
    const action = await screen.findByRole("button", { name: runsCopy.open });
    await user.click(action);
    await screen.findByRole("radio", { name: /Pause automatic runs/ });
    await user.keyboard("{Escape}");

    await waitFor(() => expect(action).toHaveFocus());
    expect(api.beginWorkspaceStop).not.toHaveBeenCalled();
    expect(screen.getByText(runsCopy.running)).toBeVisible();
  });

  it("retains the action the owner reviewed when a refresh races with confirmation", async () => {
    vi.mocked(api.getWorkspaceStop)
      .mockResolvedValueOnce({ stopped: false, revision: 4, runs: [] })
      .mockResolvedValue({ stopped: true, revision: 5, runs: [run] });
    vi.mocked(api.beginWorkspaceStop).mockRejectedValue(new Error("Stop changed"));
    const client = show();
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: runsCopy.open }));
    await user.click(await screen.findByRole("radio", { name: /Stop everything/ }));

    client.setQueryData(queryKey, { stopped: true, revision: 5, runs: [run] });
    await waitFor(() => expect(screen.getByText(runsCopy.stopped)).toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: runsCopy.stop_confirm }));

    expect(await screen.findByRole("alert")).toHaveTextContent(copy.save_failed);
    expect(api.beginWorkspaceStop).toHaveBeenCalledWith(workspace.id, { stopped: true, revision: 4 });
    expect(api.confirmWorkspaceStop).not.toHaveBeenCalled();
    expect(screen.getByText(runsCopy.stopped)).toBeVisible();
  });

  it("stops while paused, keeps Pause on restore and prevents duplicate passkey requests", async () => {
    vi.mocked(api.getWorkspaceStop)
      .mockResolvedValueOnce({ stopped: false, revision: 4, runs: [] })
      .mockResolvedValueOnce({ stopped: true, revision: 5, runs: [run] })
      .mockResolvedValueOnce({ stopped: false, revision: 6, runs: [] });
    vi.mocked(api.beginWorkspaceStop).mockResolvedValue({
      ceremony: "ceremony", options: { challenge: "challenge" }, expires_in: 60,
    });
    const credential = Promise.withResolvers<Record<string, unknown>>();
    vi.mocked(getPasskey)
      .mockReturnValueOnce(credential.promise)
      .mockResolvedValueOnce({ id: "passkey" });
    vi.mocked(api.confirmWorkspaceStop)
      .mockResolvedValueOnce({ stopped: true, revision: 5 })
      .mockResolvedValueOnce({ stopped: false, revision: 6 });
    show(true, new QueryClient(), { dispatch: { paused: true, paused_reason: "Review" } });

    const user = userEvent.setup();
    expect(await screen.findByText(runsCopy.paused)).toBeVisible();
    await user.click(screen.getByRole("button", { name: runsCopy.stop_open }));
    const confirm = screen.getByRole("button", { name: runsCopy.stop_confirm });
    await user.dblClick(confirm);

    expect(confirm).toBeDisabled();
    expect(screen.getByRole("button", { name: enCommon.cancel })).toHaveFocus();
    expect(api.beginWorkspaceStop).toHaveBeenCalledTimes(1);
    credential.resolve({ id: "passkey" });
    expect(await screen.findByText(runsCopy.stopped)).toBeVisible();

    await user.click(await screen.findByRole("button", { name: runsCopy.allow }));
    await user.click(within(screen.getByRole("region", { name: runsCopy.open })).getByRole("button", { name: runsCopy.allow }));
    expect(await screen.findByText(runsCopy.paused)).toBeVisible();
    expect(screen.getByText(/Review/)).toBeVisible();
  });

  it("keeps the panel available after passkey dismissal so the owner can retry", async () => {
    vi.mocked(api.getWorkspaceStop).mockResolvedValue({ stopped: false, revision: 4, runs: [] });
    vi.mocked(api.beginWorkspaceStop).mockResolvedValue({
      ceremony: "ceremony", options: { challenge: "challenge" }, expires_in: 60,
    });
    vi.mocked(getPasskey).mockRejectedValue(new Error("Dismissed"));
    vi.mocked(isPasskeyPromptDismissed).mockReturnValue(true);
    show();

    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: runsCopy.open }));
    await user.keyboard("{ArrowRight}");
    const confirm = screen.getByRole("button", { name: runsCopy.stop_confirm });
    await user.click(confirm);

    expect(await screen.findByRole("alert")).toHaveTextContent(runsCopy.passkey_cancelled);
    expect(confirm).toBeEnabled();
    expect(api.confirmWorkspaceStop).not.toHaveBeenCalled();
    expect(screen.getByText(runsCopy.running)).toBeVisible();
  });

  it("preserves the reason when the workspace rejects a pause", async () => {
    vi.mocked(api.getWorkspaceStop).mockResolvedValue({ stopped: false, revision: 4, runs: [] });
    vi.mocked(api.listWorkspaces).mockResolvedValue([{ id: workspace.id, settings: {} } as Awaited<ReturnType<typeof api.listWorkspaces>>[number]]);
    vi.mocked(api.updateWorkspace).mockRejectedValue(new Error("Save rejected"));
    show();

    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: runsCopy.open }));
    const reason = screen.getByRole("textbox", { name: enSettings.dispatch_pause.reason_label });
    await user.type(reason, "Review");
    await user.click(screen.getByRole("button", { name: runsCopy.pause }));

    expect(await screen.findByRole("alert")).toHaveTextContent(enSettings.dispatch_pause.toast_failed);
    expect(api.updateWorkspace).toHaveBeenCalledWith(workspace.id, {
      settings: { dispatch: { paused: true, paused_reason: "Review" } },
    });
    expect(reason).toHaveValue("Review");
  });

  it("computes the end choices in local time", () => {
    const now = new Date(2030, 0, 31, 22, 30);
    expect(pauseEnd("resume", now)).toBeNull();
    expect(pauseEnd("4h", now)).toEqual(new Date(2030, 1, 1, 2, 30));
    expect(pauseEnd("tomorrow", now)).toEqual(new Date(2030, 1, 1, 9));
  });
});
