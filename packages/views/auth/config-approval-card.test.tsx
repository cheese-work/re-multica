import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, expect, test, vi } from "vitest";
import auth from "../locales/en/auth.json";
import { approvalReference, ConfigApprovalCard, withoutApprovalReference } from "./config-approval-card";

const { request, getPasskey } = vi.hoisted(() => ({ request: vi.fn(), getPasskey: vi.fn() }));
vi.mock("@multica/core/api", async (original) => ({
  ...await original<typeof import("@multica/core/api")>(),
  getApi: () => ({ request }),
}));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "workspace" }));
vi.mock("@multica/core/auth", () => ({ useAuthStore: () => "user" }));
vi.mock("@multica/core/paths", () => ({ useWorkspacePaths: () => ({ settings: () => "/settings" }) }));
vi.mock("../i18n", () => ({ useT: () => ({ t: (select: (resources: typeof auth) => unknown) => select(auth) }) }));
vi.mock("./passkey", () => ({ getPasskey, passkeysUsable: () => true }));

const id = "01234567-89ab-7def-8123-456789abcdef";
const endpoint = "/api/workspaces/workspace/confirmations/" + id;
const profile = {
  status: "pending", operation: "agent.profile.update.v1", can_decide: true,
  changes: {
    before: { description: "Old profile", conversation_starters: [] },
    after: { description: "New profile", conversation_starters: [{ label: "CEO", prompt: "Review decisions" }] },
  },
};

function show() {
  render(<QueryClientProvider client={new QueryClient()}><ConfigApprovalCard proposalId={id} /></QueryClientProvider>);
}

beforeEach(() => vi.resetAllMocks());

test("one click verifies the stored profile, then recovers the receipt after a lost response", async () => {
  request.mockResolvedValueOnce(profile)
    .mockResolvedValueOnce({ ceremony: "ceremony", options: { challenge: "challenge" } })
    .mockRejectedValueOnce(new Error("connection closed"))
    .mockResolvedValueOnce({ status: "applied" });
  getPasskey.mockResolvedValue({ id: "proof" });
  show();
  expect(await screen.findByText("Description: Old profile")).toBeVisible();
  expect(screen.getByText("Description: New profile")).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Approve with passkey" }));
  expect(await screen.findByText("Agent profile updated")).toBeVisible();
  expect(getPasskey).toHaveBeenCalledTimes(1);
  expect(request).toHaveBeenCalledWith(endpoint + "/apply", {
    method: "POST", body: JSON.stringify({ ceremony: "ceremony", credential: { id: "proof" } }),
  });
  expect(request).toHaveBeenCalledWith(endpoint + "/receipt");
});

test("renders the GitHub link and declines without starting a passkey ceremony", async () => {
  request.mockResolvedValueOnce({
    status: "pending", operation: "workspace.repo.add.v1", can_decide: true,
    changes: [{ url: "https://github.com/example/repo" }],
  }).mockResolvedValueOnce({ status: "declined" });
  show();
  expect(await screen.findByRole("link", { name: "https://github.com/example/repo" })).toHaveAttribute("target", "_blank");
  fireEvent.click(screen.getByRole("button", { name: "Decline" }));
  expect(await screen.findByText("Request declined")).toBeVisible();
  expect(getPasskey).not.toHaveBeenCalled();
});

test("a status-only response does not expose a diff or decision controls", async () => {
  request.mockResolvedValueOnce({ status: "pending", changes: profile.changes, can_decide: true });
  show();
  await waitFor(() => expect(request).toHaveBeenCalled());
  expect(screen.queryByText("New profile")).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Approve with passkey" })).not.toBeInTheDocument();
});

test("a stale card offers a fresh request and no passkey action", async () => {
  request.mockResolvedValueOnce({ ...profile, status: "stale", can_decide: false });
  show();
  expect(await screen.findByRole("button", { name: "Ask for a new request" })).toBeVisible();
  expect(screen.queryByRole("button", { name: "Approve with passkey" })).not.toBeInTheDocument();
});

test("accepts a standalone reference without exposing the reference in message prose", () => {
  const marker = `[[config-approval:${id}]]`;
  expect(approvalReference(`Approval requested.\n\n${marker}`)).toBe(id);
  expect(withoutApprovalReference(`Approval requested.\n\n${marker}`)).toBe("Approval requested.");
  expect(approvalReference(`Example: ${marker}`)).toBeUndefined();
});
