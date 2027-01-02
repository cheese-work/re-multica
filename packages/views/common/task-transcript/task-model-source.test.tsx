import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { renderWithI18n } from "../../test/i18n";
import { TaskModelSource } from "./task-model-source";

const { settings, source } = vi.hoisted(() => ({ settings: vi.fn(), source: vi.fn() }));
vi.mock("@multica/core/api", () => ({
  api: { getTaskModelSource: source, getModelConnection: settings },
}));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "workspace" }));
vi.mock("@multica/core/paths", async (original) => ({
  ...(await original<typeof import("@multica/core/paths")>()),
  useCurrentWorkspace: () => ({ slug: "fixture" }),
}));

afterEach(() => {
  cleanup();
  settings.mockReset();
  source.mockReset();
});

const cap = "workspace_model_spend_limit: spent 2800000, remaining 2200000, required 2240000 microusd";

function show(error: string | null, canManage: boolean, machine?: string, status?: string, charge_microusd: number | null = null) {
  source.mockResolvedValue({ source: "multica", model: "claude-sonnet-5-6", requests: 2, charge_microusd });
  settings.mockResolvedValue({ can_manage: canManage });
  renderWithI18n(
    <QueryClientProvider client={new QueryClient()}>
      <TaskModelSource taskId="task" open models={["claude-opus-5-6"]} error={error} machine={machine} status={status} />
    </QueryClientProvider>,
  );
}

it.each([cap, "model run budget is unavailable", "model gateway refused the connection"])(
  "links administrators to the workspace settings for %s", async (error) => {
    show(error, true);
    const link = await screen.findByRole("link", { name: "Model connections" });
    expect(link.getAttribute("href")).toBe("/fixture/settings?tab=model-connections");
    expect(screen.getByText(/Multica · claude-opus-5-6/)).toBeTruthy();
    if (error !== cap) expect(screen.queryByText(/Spent/)).toBeNull();
  },
);

it("explains the reserve to members without a management link", async () => {
  show(cap, false);
  await screen.findByText(/Spent \$2.80, \$2.20 left, \$2.24 needed/);
  expect(screen.queryByRole("link")).toBeNull();
});

it("does not treat a task error as a connection failure", async () => {
  show("command failed", true);
  await screen.findByText(/Multica · claude-opus-5-6/);
  expect(settings).not.toHaveBeenCalled();
  expect(screen.queryByRole("link")).toBeNull();
});

it.each([true, false])("shows the run machine on failure for admin=%s", async (canManage) => {
  show("model gateway refused the connection", canManage, "Fixture machine");
  expect(await screen.findByText(/Machine: Fixture machine/)).toBeTruthy();
  if (canManage) {
    expect(await screen.findByRole("link", { name: "Model connections" })).toBeTruthy();
  } else {
    expect(await screen.findByText(/Ask a workspace administrator to check it/)).toBeTruthy();
    expect(screen.queryByRole("link")).toBeNull();
  }
});

it("prefers the requested model on failure", async () => {
  show("command failed", false, undefined, "failed");
  await screen.findByText(/Multica · claude-sonnet-5-6/);
  expect(screen.queryByText(/Requests:/)).toBeNull();
});

it.each([null, 300])("shows completed request count with charge %s", async (charge_microusd) => {
  show(null, false, undefined, "completed", charge_microusd);
  await screen.findByText("Requests: 2");
  if (charge_microusd === null) expect(screen.queryByText(/Charge:/)).toBeNull();
  else expect(screen.getByText("Charge: $0.0003")).toBeTruthy();
});
