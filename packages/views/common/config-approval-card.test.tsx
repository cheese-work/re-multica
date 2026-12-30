import { fireEvent, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, expect, it, vi } from "vitest";
import { renderWithI18n } from "../test/i18n";
import { ConfigApprovalCard } from "./config-approval-card";

const { get, decide, begin, passkey, receipt, copy } = vi.hoisted(() => ({
  get: vi.fn(), decide: vi.fn(), begin: vi.fn(), passkey: vi.fn(), receipt: vi.fn(), copy: vi.fn(),
}));

vi.mock("@multica/core/api", () => ({
  api: { configApproval: get, configApprovalDecision: decide, beginConfigApproval: begin, configApprovalReceipt: receipt },
  ApiError: class extends Error { constructor(readonly status: number) { super("failure"); } },
  errorCode: () => undefined,
}));
vi.mock("@multica/core/auth", () => ({
  useAuthStore: (select: (state: { user: { id: string } }) => unknown) => select({ user: { id: "owner" } }),
}));
vi.mock("@multica/core/paths", () => ({ useWorkspacePaths: () => ({ settings: () => "/settings" }) }));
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

function open() {
  renderWithI18n(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ConfigApprovalCard workspaceId="workspace" proposalId="proposal" />
    </QueryClientProvider>,
  );
}

beforeEach(() => vi.resetAllMocks());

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
