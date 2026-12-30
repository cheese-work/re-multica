import { fireEvent, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, expect, it, vi } from "vitest";
import { renderWithI18n } from "../test/i18n";
import { ConfigApprovalCard } from "./config-approval-card";

const { get, decide, begin, passkey, receipt } = vi.hoisted(() => ({
  get: vi.fn(), decide: vi.fn(), begin: vi.fn(), passkey: vi.fn(), receipt: vi.fn(),
}));

vi.mock("@multica/core/api", () => ({
  api: { configApproval: get, configApprovalDecision: decide, beginConfigApproval: begin, configApprovalReceipt: receipt },
  ApiError: class extends Error { constructor(readonly status: number) { super("failure"); } },
  errorCode: () => undefined,
}));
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

function open(onRequestAgain?: () => Promise<unknown>) {
  renderWithI18n(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ConfigApprovalCard workspaceId="workspace" proposalId="proposal" onRequestAgain={onRequestAgain} />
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
  expect(await screen.findByText("Applied and verified")).toBeInTheDocument();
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
  const requestAgain = vi.fn().mockResolvedValue(undefined);
  open(requestAgain);
  fireEvent.click(await screen.findByRole("button", { name: "Approve with passkey" }));
  fireEvent.click(await screen.findByRole("button", { name: "Ask for a new request" }));
  expect(await screen.findByText("New request sent.")).toBeInTheDocument();
  expect(requestAgain).toHaveBeenCalledOnce();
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

it("opens the GitHub repository in a new tab and can decline without a passkey", async () => {
  const url = "https://github.com/example/briefing";
  get.mockResolvedValue({ status: "pending", can_decide: true, operation: "workspace.repo.add.v1",
    changes: [{ url, description: "Deployment notes", sparse_paths: ["docs/deploy"] }] });
  decide.mockResolvedValue({ status: "declined" });
  open();
  const link = await screen.findByRole("link", { name: url });
  expect(link).toHaveAttribute("href", url);
  expect(link).toHaveAttribute("target", "_blank");
  expect(screen.getByText("docs/deploy")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Decline" }));
  expect(await screen.findByText("Declined")).toBeInTheDocument();
  expect(passkey).not.toHaveBeenCalled();
});

it("offers a new request immediately for a stale preview without starting a passkey", async () => {
  get.mockResolvedValue({ ...profile, status: "stale", can_decide: false });
  const requestAgain = vi.fn().mockResolvedValue(undefined);
  open(requestAgain);
  fireEvent.click(await screen.findByRole("button", { name: "Ask for a new request" }));
  expect(await screen.findByText("New request sent.")).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Approve with passkey" })).not.toBeInTheDocument();
  expect(begin).not.toHaveBeenCalled();
});
