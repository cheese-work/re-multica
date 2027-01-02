import { ApiError } from "@multica/core/api";
import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, expect, it, vi } from "vitest";
import { renderWithI18n } from "../test/i18n";
import { ConfigApprovalCard } from "./config-approval-card";
import { SourceApprovalCards } from "./source-approval-cards";

const { get, decide, begin, passkey, receipt, copy, list, remind, canViewApprovals } = vi.hoisted(() => ({
  get: vi.fn(), decide: vi.fn(), begin: vi.fn(), passkey: vi.fn(), receipt: vi.fn(), copy: vi.fn(), list: vi.fn(), remind: vi.fn(), canViewApprovals: vi.fn(),
}));

vi.mock("@multica/core/api", () => ({
  api: { configApprovals: list, configApproval: get, remindConfigApproval: remind, configApprovalDecision: decide, beginConfigApproval: begin, configApprovalReceipt: receipt },
  ApiError: class extends Error { constructor(message: string, readonly status: number) { super(message); } },
  errorCode: (error: { code?: string }) => error.code,
}));
vi.mock("@multica/core/auth", () => ({
  useAuthStore: (select: (state: { user: { id: string; timezone: string } }) => unknown) => select({ user: { id: "owner", timezone: "Asia/Ho_Chi_Minh" } }),
}));
vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "workspace", action_access: { view_config_approvals: canViewApprovals() } }),
  useWorkspacePaths: () => ({ settings: () => "/settings" }),
}));
vi.mock("@multica/ui/lib/clipboard", () => ({ copyText: copy }));
vi.mock("../auth/passkey", () => ({
  getPasskey: passkey,
  isPasskeyPromptDismissed: () => false,
  passkeysUsable: () => true,
}));

const profile = {
  status: "pending",
  operation: "agent.profile.update.v1",
  target_name: "Briefing assistant",
  can_decide: true,
  changes: {
    before: { description: "Old description", conversation_starters: [] },
    after: { description: "New description", conversation_starters: [{ label: "Brief me", prompt: "Briefing instructions ".repeat(20) }] },
  },
};

function open(card = <ConfigApprovalCard workspaceId="workspace" proposalId="proposal" />) {
  renderWithI18n(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      {card}
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.resetAllMocks();
  canViewApprovals.mockReturnValue(true);
});

it("skips approval discovery when the workspace denies access", () => {
  canViewApprovals.mockReturnValue(false);
  open(<SourceApprovalCards conversation="issue_id" conversationId="issue" sourceId="comment" />);
  expect(list).not.toHaveBeenCalled();
});

it("shows safe waiting details and retries a reminder from a shared issue", async () => {
  list.mockResolvedValue([{ id: "proposal", source_id: "comment" }]);
  get.mockResolvedValue({
    status: "pending",
    waiting: { owner_name: "Mai Trần", can_remind: true, ask_in_issue: false },
  });
  remind.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce({
    sent: true, next_at: new Date(Date.now() + 24 * 60 * 60 * 1000).toISOString(),
  });
  open(<SourceApprovalCards conversation="issue_id" conversationId="issue" sourceId="comment" />);
  expect(await screen.findByText("Mai Trần · Workspace owner")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Remind" }));
  fireEvent.click(await screen.findByRole("button", { name: "Try again" }));
  expect(await screen.findByText(/^Reminder sent/)).toHaveFocus();
  expect(screen.queryByRole("button", { name: "Approve with passkey" })).not.toBeInTheDocument();
});

it("replaces Waiting with the stale notice when the reminder is refused", async () => {
  get.mockResolvedValueOnce({
    status: "pending",
    waiting: { owner_name: "Mai Trần", can_remind: true, ask_in_issue: false },
  }).mockResolvedValue({ status: "stale" });
  remind.mockRejectedValue(new ApiError("Request is stale", 409, "Conflict"));
  open();
  fireEvent.click(await screen.findByRole("button", { name: "Remind" }));
  expect(await screen.findByText("This request is out of date. Ask for a new request.")).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: /remind|try again/i })).not.toBeInTheDocument();
});

it("routes a private repository request to a shared issue and shows its outcome", async () => {
  get.mockResolvedValueOnce({ status: "pending", waiting: { owner_name: "Mai Trần", can_remind: false, ask_in_issue: true } })
    .mockResolvedValueOnce({ status: "declined" });
  open();
  expect(await screen.findByText("Ask in a shared issue")).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Remind" })).not.toBeInTheDocument();
  open(<ConfigApprovalCard workspaceId="workspace" proposalId="outcome" />);
  expect(await screen.findByText("Declined")).toBeInTheDocument();
});

it("opens the card located at the owner's source comment", async () => {
  list.mockResolvedValue([{ id: "proposal", source_id: "comment" }, { id: "other", source_id: "reply" }]);
  get.mockResolvedValue(profile);
  open(<SourceApprovalCards conversation="issue_id" conversationId="issue" sourceId="comment" />);
  expect(await screen.findByText("New description")).toBeInTheDocument();
  expect(list).toHaveBeenCalledWith("workspace", "issue_id", "issue");
  expect(get.mock.calls).toEqual([["workspace", "proposal"]]);
});

it("reviews the exact profile, folds long prompts and applies with one passkey", async () => {
  get.mockResolvedValue(profile);
  begin.mockResolvedValue({ ceremony: "ticket", options: { challenge: "challenge" } });
  passkey.mockResolvedValue({ id: "assertion" });
  decide.mockResolvedValueOnce({ status: "applied", applied_at: "2026-12-30T07:00:00Z" });
  open();
  expect(await screen.findByText("New description")).toBeInTheDocument();
  expect(screen.getByText("Show full prompt").closest("details")).not.toHaveAttribute("open");
  fireEvent.click(screen.getByRole("button", { name: "Approve with passkey" }));
  expect(await screen.findByText(/^Applied and verified/)).toBeInTheDocument();
  expect(passkey).toHaveBeenCalledTimes(1);
  expect(decide).toHaveBeenCalledWith("workspace", "proposal", "apply", { ceremony: "ticket", credential: { id: "assertion" } });
});

it("keeps status-only responses free of values and controls", async () => {
  get.mockResolvedValue({ status: "pending", changes: profile.changes });
  open();
  await waitFor(() => expect(get).toHaveBeenCalledOnce());
  expect(screen.queryByText("New description")).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Approve with passkey" })).not.toBeInTheDocument();
});

it("lets the owner ask again immediately after apply fails", async () => {
  get.mockResolvedValue(profile);
  begin.mockResolvedValue({ ceremony: "ticket", options: { challenge: "challenge" } });
  passkey.mockResolvedValue({ id: "assertion" });
  decide.mockRejectedValue(new Error("apply error"));
  receipt.mockRejectedValue(new Error("receipt unavailable"));
  copy.mockResolvedValue(true);
  open();
  fireEvent.click(await screen.findByRole("button", { name: "Approve with passkey" }));
  fireEvent.click(await screen.findByRole("button", { name: "Copy a new request" }));
  expect(await screen.findByText("Request copied. Paste it into the original conversation.")).toBeInTheDocument();
  expect(copy).toHaveBeenCalledWith(expect.stringContaining("proposal proposal"));
});

it("recovers a verified receipt after losing the apply response", async () => {
  get.mockResolvedValue(profile);
  begin.mockResolvedValue({ ceremony: "ticket", options: { challenge: "challenge" } });
  passkey.mockResolvedValue({ id: "assertion" });
  decide.mockRejectedValue(new Error("connection lost"));
  receipt.mockResolvedValue({ status: "applied" });
  open();
  fireEvent.click(await screen.findByRole("button", { name: "Approve with passkey" }));
  expect(await screen.findByText("Applied and verified")).toBeInTheDocument();
  expect(receipt).toHaveBeenCalledWith("workspace", "proposal");
  expect(decide).toHaveBeenCalledOnce();
});

it("declines a profile proposal without a passkey", async () => {
  get.mockResolvedValue(profile);
  decide.mockResolvedValue({ status: "declined" });
  open();
  fireEvent.click(await screen.findByRole("button", { name: "Decline" }));
  expect(await screen.findByText("Declined")).toBeInTheDocument();
  expect(passkey).not.toHaveBeenCalled();
});

it("offers a new request immediately for a stale preview without starting a passkey", async () => {
  get.mockResolvedValue({ ...profile, status: "stale", can_decide: false });
  copy.mockResolvedValue(true);
  open();
  fireEvent.click(await screen.findByRole("button", { name: "Copy a new request" }));
  expect(await screen.findByText("Request copied. Paste it into the original conversation.")).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Approve with passkey" })).not.toBeInTheDocument();
  expect(begin).not.toHaveBeenCalled();
});

it("opens a repository approval at its source and verifies a one-passkey apply", async () => {
  const url = "https://github.com/example/repository";
  list.mockResolvedValue([{ id: "proposal", source_id: "comment" }]);
  get.mockResolvedValue({
    status: "pending", operation: "workspace.repo.add.v1", can_decide: true,
    changes: [{ url, description: "Shared tooling", sparse_paths: ["tools"] }],
  });
  begin.mockResolvedValue({ ceremony: "ticket", options: { challenge: "challenge" } });
  passkey.mockResolvedValue({ id: "assertion" });
  decide.mockResolvedValue({ status: "applied" });
  open(<SourceApprovalCards conversation="issue_id" conversationId="issue" sourceId="comment" />);
  expect(await screen.findByRole("link", { name: url })).toHaveAttribute("href", url);
  expect(screen.getByText("Shared tooling")).toBeInTheDocument();
  expect(screen.getByText("tools")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Approve with passkey" }));
  expect(await screen.findByText("Applied and verified")).toBeInTheDocument();
  expect(passkey).toHaveBeenCalledOnce();
});

it("shows the exact SSH clone address and links it to the GitHub repository", async () => {
  const url = "git@github.com:example/repository.git";
  get.mockResolvedValue({
    status: "pending", operation: "workspace.repo.add.v1", can_decide: true,
    changes: [{ url }],
  });
  open();
  expect(await screen.findByRole("link", { name: url })).toHaveAttribute("href", "https://github.com/example/repository");
});

it.each([true, false])("reviews and applies the machine request with paused=%s", async (paused) => {
  const pauseReason = "  Maintenance\u200B window\nKeep this exact  ";
  get.mockResolvedValue({
    status: "pending", operation: "machine.pause.update.v1", can_decide: true,
    expires_at: "2027-01-03T02:02:22Z",
    reason: "Prepare\u202E for an update",
    changes: { machine_name: "Test machine", active_runs: 2, paused, pause_reason: paused ? pauseReason : undefined },
  });
  begin.mockResolvedValue({ ceremony: "ticket", options: { challenge: "challenge" } });
  passkey.mockResolvedValue({ id: "assertion" });
  decide.mockResolvedValue({ status: "applied" });

  open();
  expect(await screen.findByRole("heading", { name: paused ? "Pause Test machine" : "Resume Test machine" })).toBeVisible();
  expect(screen.getByText("Prepare⟦U+202E⟧ for an update")).toBeVisible();
  expect(screen.getByText("Answer by Jan 3, 2027, 9:02 AM")).toBeVisible();
  expect(screen.getByText("Active runs").nextElementSibling).toHaveTextContent(/^2$/);
  if (paused) {
    expect(screen.getByText("Pause reason").nextElementSibling?.textContent).toBe("  Maintenance⟦U+200B⟧ window\nKeep this exact  ");
  } else {
    expect(screen.queryByText("Pause reason")).not.toBeInTheDocument();
  }
  fireEvent.click(screen.getByRole("button", { name: "Approve with passkey" }));
  expect(await screen.findByText("Applied and verified")).toBeVisible();
  expect(passkey).toHaveBeenCalledOnce();
  expect(decide).toHaveBeenCalledWith("workspace", "proposal", "apply", { ceremony: "ticket", credential: { id: "assertion" } });
});

const brake = {
  status: "pending", operation: "workspace.settings.patch.v1", can_decide: true,
  changes: { after: { provider_limits: { enabled: true, claude: {
    mode: "saver", reason: "Preserve capacity", until: "2099-01-01T00:00:00Z",
  } } } },
  provider_brake_impacts: [
    { agent_id: "captain", provider: "claude", name: "Captain Lead", autopilots: [], private_autopilots: 0 },
    { agent_id: "sysadmin", provider: "claude", name: "SysAdminus", autopilots: ["Host health"], private_autopilots: 1 },
  ],
};

it("requires a separate confirmation for each agent without a provider route", async () => {
  get.mockResolvedValue(brake);
  begin.mockResolvedValue({ ceremony: "ticket", options: { challenge: "challenge" } });
  passkey.mockResolvedValue({ id: "assertion" });
  decide.mockResolvedValue({ status: "applied" });
  open();
  expect(await screen.findByText("Host health")).toBeInTheDocument();
  const approve = screen.getByRole("button", { name: "Approve with passkey" });
  expect(approve).toBeDisabled();
  fireEvent.click(screen.getByRole("checkbox", { name: /Captain Lead/ }));
  expect(approve).toBeDisabled();
  fireEvent.click(screen.getByRole("checkbox", { name: /SysAdminus/ }));
  fireEvent.click(approve);
  await waitFor(() => expect(decide).toHaveBeenCalledWith("workspace", "proposal", "apply", {
    ceremony: "ticket", credential: { id: "assertion" },
    provider_brake_confirmations: ["claude/captain", "claude/sysadmin"],
  }));
});

it("locks approval after a stale refusal until a successful explicit recheck", async () => {
  const updated = { ...brake, provider_brake_impacts: brake.provider_brake_impacts.slice(0, 1) };
  get.mockResolvedValueOnce(brake).mockRejectedValueOnce(new Error("offline")).mockResolvedValue(updated);
  begin.mockResolvedValue({ ceremony: "ticket", options: { challenge: "challenge" } });
  passkey.mockResolvedValue({ id: "assertion" });
  receipt.mockRejectedValue(new Error("no receipt"));
  decide.mockRejectedValueOnce({ code: "provider_brake_confirmation_required" }).mockResolvedValue({ status: "applied" });
  open();
  fireEvent.click(await screen.findByRole("checkbox", { name: /Captain Lead/ }));
  fireEvent.click(screen.getByRole("checkbox", { name: /SysAdminus/ }));
  const approve = screen.getByRole("button", { name: "Approve with passkey" });
  fireEvent.click(approve);
  expect(await screen.findByText(/^Provider routes changed/)).toBeInTheDocument();
  expect(get).toHaveBeenCalledOnce();
  expect(approve).toBeDisabled();

  fireEvent.click(screen.getByRole("button", { name: "Check routes again" }));
  const retry = await screen.findByRole("button", { name: "Retry route check" });
  expect(approve).toBeDisabled();
  expect(screen.getByRole("button", { name: "Decline" })).toBeEnabled();
  fireEvent.click(retry);
  await waitFor(() => expect(screen.queryByRole("checkbox", { name: /SysAdminus/ })).not.toBeInTheDocument());
  const captain = screen.getByRole("checkbox", { name: /Captain Lead/ });
  expect(captain).not.toBeChecked();
  expect(approve).toBeDisabled();
  fireEvent.click(captain);
  fireEvent.click(approve);
  expect(await screen.findByText("Applied and verified")).toBeInTheDocument();
  expect(decide).toHaveBeenLastCalledWith("workspace", "proposal", "apply", {
    ceremony: "ticket", credential: { id: "assertion" }, provider_brake_confirmations: ["claude/captain"],
  });
});

it("shows the destination and resets confirmations when a proactive recheck changes the list", async () => {
  const updated = { ...brake, provider_brake_impacts: brake.provider_brake_impacts.slice(0, 1) };
  let finishCheck!: (value: typeof brake) => void;
  get.mockResolvedValueOnce(brake).mockImplementationOnce(() => new Promise((resolve) => { finishCheck = resolve; }));
  open();
  expect(await screen.findByText("Work with an available route moves to OpenAI.")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("checkbox", { name: /Captain Lead/ }));
  fireEvent.click(screen.getByRole("checkbox", { name: /SysAdminus/ }));
  const approve = screen.getByRole("button", { name: "Approve with passkey" });
  expect(approve).toBeEnabled();
  fireEvent.click(screen.getByRole("button", { name: "Check routes again" }));
  expect(await screen.findByText("Checking routes...")).toBeInTheDocument();
  expect(approve).toBeDisabled();
  await act(async () => finishCheck(updated));
  await waitFor(() => expect(screen.getByRole("checkbox", { name: /Captain Lead/ })).not.toBeChecked());
  expect(approve).toBeDisabled();
});
