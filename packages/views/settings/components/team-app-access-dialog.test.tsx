import { act, cleanup, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { api, SecondFactorCancelledError } from "@multica/core/api";
import { toast } from "sonner";
import { useState } from "react";
import { renderWithI18n } from "../../test/i18n";
import { TeamAppAccessDialog } from "./team-app-access-dialog";

vi.mock("@multica/core/api", async (original) => ({
  ...(await original<object>()),
  api: { getTeamAppAccess: vi.fn(), setTeamAppAccess: vi.fn() },
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

afterEach(() => {
  cleanup();
  vi.resetAllMocks();
});

function renderDialog() {
  const client = new QueryClient();
  function Wrapper() {
    const [open, setOpen] = useState(true);
    return open ? (
      <TeamAppAccessDialog wsId="ws" member={{ id: "member", name: "Sam Rivera" }} close={() => setOpen(false)} />
    ) : <button onClick={() => setOpen(true)}>Reopen access</button>;
  }
  renderWithI18n(<QueryClientProvider client={client}><Wrapper /></QueryClientProvider>);
}

it("grants access, then requires confirmation to remove it", async () => {
  let enabled = false;
  vi.mocked(api.getTeamAppAccess).mockImplementation(async () => enabled);
  vi.mocked(api.setTeamAppAccess).mockImplementation(async (_ws, _member, next) => { enabled = next; return next; });
  const user = userEvent.setup();
  renderDialog();
  expect(await screen.findByText("Off")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "Grant access" }));
  await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Team app access granted", { description: "Sam Rivera" }));
  await user.click(screen.getByRole("button", { name: "Reopen access" }));
  expect(await screen.findByText("On")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "Remove access" }));
  expect(api.setTeamAppAccess).toHaveBeenCalledTimes(1);
  expect(screen.getByText(/remove this member’s permission/i)).toBeVisible();
  await user.click(screen.getByRole("button", { name: "Remove access" }));
  await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Team app access removed", { description: "Sam Rivera" }));
  expect(api.setTeamAppAccess).toHaveBeenNthCalledWith(2, "ws", "member", false);
});

it.each([new Error("failed"), new SecondFactorCancelledError("cancelled")])(
  "keeps the last confirmed value after %s",
  async (error) => {
    vi.mocked(api.getTeamAppAccess).mockResolvedValue(false);
    vi.mocked(api.setTeamAppAccess).mockRejectedValue(error);
    const user = userEvent.setup();
    renderDialog();
    await user.click(await screen.findByRole("button", { name: "Grant access" }));
    await waitFor(() => expect(api.setTeamAppAccess).toHaveBeenCalled());
    expect(toast.success).not.toHaveBeenCalled();
    if (!(error instanceof SecondFactorCancelledError)) {
      await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not save team app access"));
    }
    await user.click(screen.getByRole("button", { name: "Reopen access" }));
    expect(await screen.findByText("Off")).toBeVisible();
  },
);

it.each([
  { enabled: false, choice: "Grant access", confirmed: "Off" },
  { enabled: true, choice: "Remove access", confirmed: "On" },
])("fails $choice offline and preserves $confirmed after reconnecting", async ({ enabled, choice, confirmed }) => {
  vi.mocked(api.getTeamAppAccess).mockResolvedValue(enabled);
  const user = userEvent.setup();
  renderDialog();
  expect(await screen.findByText(confirmed)).toBeVisible();
  if (enabled) await user.click(screen.getByRole("button", { name: choice }));
  const online = vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
  try {
    act(() => window.dispatchEvent(new Event("offline")));
    await user.click(screen.getByRole("button", { name: choice }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not save team app access"));
    expect(toast.success).not.toHaveBeenCalled();
    expect(api.setTeamAppAccess).not.toHaveBeenCalled();
  } finally {
    online.mockRestore();
    act(() => window.dispatchEvent(new Event("online")));
  }
  await user.click(screen.getByRole("button", { name: "Reopen access" }));
  expect(await screen.findByText(confirmed)).toBeVisible();
  expect(api.setTeamAppAccess).not.toHaveBeenCalled();
});
