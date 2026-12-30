import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { I18nProvider } from "@multica/core/i18n/react";
import { api } from "@multica/core/api";
import { getPasskey } from "../../auth/passkey";
import enCommon from "../../locales/en/common.json";
import enSettings from "../../locales/en/settings.json";
import { WorkspaceStopSection } from "./workspace-stop-section";

vi.mock("@multica/core/api", () => ({
  api: { getWorkspaceStop: vi.fn(), beginWorkspaceStop: vi.fn(), confirmWorkspaceStop: vi.fn() },
  errorCode: () => undefined,
}));
vi.mock("../../auth/passkey", () => ({
  getPasskey: vi.fn(),
  isPasskeyPromptDismissed: () => false,
  passkeysUsable: () => true,
}));

const copy = enSettings.workspace_stop;
const run = { id: "run-1", title: "Prepare issue summary", agent: "Ada" };
const workspace = { id: "ws-1", name: "Example" };
const queryKey = ["workspace-stop", workspace.id, "viewer", true];

function show(canManage = true, client = new QueryClient()) {
  render(
    <QueryClientProvider client={client}>
      <I18nProvider locale="en" resources={{ en: { settings: enSettings, common: enCommon } }}>
        <WorkspaceStopSection workspace={workspace} viewerId="viewer" canManage={canManage} />
      </I18nProvider>
    </QueryClientProvider>,
  );
  return client;
}

beforeEach(() => {
  vi.resetAllMocks();
});
afterEach(cleanup);

describe("Workspace Stop", () => {
  it("shows members the active status and hides actions and run names", async () => {
    vi.mocked(api.getWorkspaceStop).mockResolvedValue({ stopped: true, revision: 3, runs: [run] });
    show(false);

    expect(await screen.findByText(copy.on)).toBeVisible();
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
    expect(await screen.findByText(copy.off)).toBeVisible();

    cleanup();
    show(true, client);

    expect(await screen.findByText(copy.on)).toBeVisible();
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
    await user.click(await screen.findByRole("button", { name: copy.turn_on }));
    const enable = within(await screen.findByRole("alertdialog", { name: copy.turn_on }));
    expect(enable.getByText(copy.confirm_on.replace("{{workspace}}", workspace.name))).toBeVisible();
    await user.click(enable.getByRole("button", { name: copy.passkey }));
    expect(await screen.findByText(run.title)).toBeVisible();

    await user.click(await screen.findByRole("button", { name: copy.turn_off }));
    const restore = within(await screen.findByRole("alertdialog", { name: copy.turn_off }));
    await user.click(restore.getByRole("button", { name: copy.passkey }));
    expect(await screen.findByText(copy.off)).toBeVisible();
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
    const action = await screen.findByRole("button", { name: copy.turn_on });
    await user.click(action);
    await screen.findByRole("alertdialog");
    await user.keyboard("{Escape}");

    await waitFor(() => expect(action).toHaveFocus());
    expect(api.beginWorkspaceStop).not.toHaveBeenCalled();
    expect(screen.getByText(copy.off)).toBeVisible();
  });

  it("retains the action the owner reviewed when a refresh races with confirmation", async () => {
    vi.mocked(api.getWorkspaceStop).mockResolvedValue({ stopped: false, revision: 4, runs: [] });
    vi.mocked(api.beginWorkspaceStop).mockRejectedValue(new Error("Stop changed"));
    const client = show();
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: copy.turn_on }));
    const dialog = within(await screen.findByRole("alertdialog", { name: copy.turn_on }));

    client.setQueryData(queryKey, { stopped: true, revision: 5, runs: [run] });
    await waitFor(() => expect(screen.getByText(copy.on)).toBeInTheDocument());
    await user.click(dialog.getByRole("button", { name: copy.passkey }));

    expect(await screen.findByRole("alert")).toHaveTextContent(copy.save_failed);
    expect(api.beginWorkspaceStop).toHaveBeenCalledWith(workspace.id, { stopped: true, revision: 4 });
    expect(api.confirmWorkspaceStop).not.toHaveBeenCalled();
    expect(screen.getByText(copy.on)).toBeVisible();
  });
});
