// @vitest-environment jsdom

import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ApiError } from "@multica/core/api";
import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "../../locales/en/common.json";
import enAgents from "../../locales/en/agents.json";

const previewAgentRunPresets = vi.hoisted(() => vi.fn());

vi.mock("@multica/core/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/api")>()),
  api: { previewAgentRunPresets },
}));

import { RunPresetPreview } from "./run-preset-preview";

function option(tier: string, state: string, reason = "", extra = {}) {
  return { tier, state, reason, model: `${tier}-model`, effort: "low", source: `${tier}-v1`, servers: null, limits: {}, ...extra };
}

function preview(work: string) {
  const locked = work === "protected" ? "protected_deep_only" : "";
  return {
    agent_id: "agent-1",
    policy_revision: "p1",
    runtime_id: "rt-1",
    work,
    current: { model: "deep-model", effort: "high" },
    options: [
      option("eco", locked ? "locked" : "unavailable", locked || "quality_evidence_missing"),
      option("balanced", locked ? "locked" : "available", locked, {
        servers: [{ id: "a", mode: "write" }],
        limits: { timeout_seconds: 300, max_total_tokens: 120000 },
      }),
      option("deep", "unsupported", "effort_unsupported"),
    ],
  };
}

function renderPreview() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <I18nProvider locale="en" resources={{ en: { common: enCommon, agents: enAgents } }}>
        <RunPresetPreview agentId="agent-1" wsId="ws-1" />
      </I18nProvider>
    </QueryClientProvider>,
  );
}

describe("RunPresetPreview", () => {
  beforeEach(() => {
    previewAgentRunPresets.mockReset();
  });

  it("compares each tier with its source, limits and the reason it cannot run", async () => {
    previewAgentRunPresets.mockImplementation(async (_id: string, work: string) => preview(work));
    renderPreview();

    const eco = await screen.findByRole("group", { name: "Eco" });
    expect(within(eco).getByText("Unavailable")).toBeTruthy();
    expect(within(eco).getByText(/No trusted quality evidence/)).toBeTruthy();
    const balanced = screen.getByRole("group", { name: "Balanced" });
    expect(within(balanced).getByText("Available")).toBeTruthy();
    expect(within(balanced).getByText(/balanced-v1/)).toBeTruthy();
    expect(within(balanced).getByText(/a · write/)).toBeTruthy();
    expect(within(balanced).getByText(/300 s/)).toBeTruthy();
    const deep = screen.getByRole("group", { name: "Deep" });
    expect(within(deep).getByText("Unsupported")).toBeTruthy();
    expect(within(deep).getByText(/does not support this effort/)).toBeTruthy();
    expect(screen.getByText(/deep-model · high/)).toBeTruthy();
    expect(previewAgentRunPresets).toHaveBeenCalledWith("agent-1", "routine");
    expect(screen.queryByRole("button", { name: /save|apply|select/i })).toBeNull();

    await userEvent.click(screen.getByRole("tab", { name: "Protected" }));
    const lockedEco = await screen.findByRole("group", { name: "Eco" });
    expect(await within(lockedEco).findByText("Locked")).toBeTruthy();
    expect(within(lockedEco).getByText(/Protected work runs on Deep only/)).toBeTruthy();
    expect(previewAgentRunPresets).toHaveBeenLastCalledWith("agent-1", "protected");
  });

  it("renders nothing when the agent has not opted in", async () => {
    previewAgentRunPresets.mockImplementation(async () => {
      throw new ApiError("not enabled", 404, "Not Found");
    });
    const { container } = renderPreview();
    await vi.waitFor(() => expect(previewAgentRunPresets).toHaveBeenCalled());
    await new Promise((r) => setTimeout(r, 0));
    expect(container.textContent).toBe("");
  });

  it("shows a failure instead of a guessed comparison", async () => {
    previewAgentRunPresets.mockImplementation(async () => {
      throw new ApiError("forbidden", 403, "Forbidden");
    });
    renderPreview();
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.queryByRole("group", { name: "Eco" })).toBeNull();
  });

  it("treats a malformed or unknown state as unavailable", async () => {
    const body = preview("routine");
    body.options[1] = option("balanced", "turbo", "brand_new_reason");
    previewAgentRunPresets.mockResolvedValue(body);
    renderPreview();
    const balanced = await screen.findByRole("group", { name: "Balanced" });
    expect(within(balanced).getByText("Unavailable")).toBeTruthy();
    expect(within(balanced).getByText(/Not available for this agent/)).toBeTruthy();
  });
});
