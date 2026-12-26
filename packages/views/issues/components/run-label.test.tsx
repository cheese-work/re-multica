import { describe, expect, it, vi } from "vitest";
import { fireEvent, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { issueKeys } from "@multica/core/issues/queries";
import type { AgentTask, TaskUsage } from "@multica/core/types";
import { renderWithI18n } from "../../test/i18n";
import { RunLabel } from "./run-label";

vi.mock("@multica/core/api", () => ({ api: { listTasksByIssue: vi.fn(() => new Promise(() => {})) } }));

const usage = (model: string, output_tokens: number): TaskUsage =>
  ({ model, output_tokens, input_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0 });
const opus = "custom:c00-anthropic:claude-opus-5-6";

function show(task: Partial<AgentTask> | null, taskId = "t1") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(issueKeys.tasks("i1"), task ? [{ id: "t1", ...task }] : []);
  return renderWithI18n(
    <QueryClientProvider client={client}><RunLabel issueId="i1" taskId={taskId} /></QueryClientProvider>,
  );
}

describe("RunLabel", () => {
  it("shows tier and model, and opens effort and the full model ID", async () => {
    show({ preset: { tier: "deep", effort: "high" }, usage: [usage("claude-haiku-5-5", 5), usage(opus, 900)] });
    const button = screen.getByRole("button", { name: "Run details: Deep, claude-opus-5-6" });
    expect(button.textContent).toBe("Deep·claude-opus-5-6");
    fireEvent.click(button);
    expect(await screen.findByText(opus)).toBeTruthy();
    expect(screen.getByText("High")).toBeTruthy();
    expect(screen.getByText("claude-haiku-5-5")).toBeTruthy();
  });

  it("shows only the model without a preset, and says effort was not recorded", async () => {
    show({ usage: [usage("llama3:8b", 3)] });
    const button = screen.getByRole("button", { name: "Run details: llama3:8b" });
    expect(button.textContent).toBe("llama3:8b");
    fireEvent.click(button);
    expect(await screen.findByText("No run preset. Effort was not recorded.")).toBeTruthy();
  });

  it("shows the tier alone while no model is reported", () => {
    show({ preset: { tier: "balanced", effort: "medium" } });
    expect(screen.getByRole("button").textContent).toBe("Balanced");
  });

  it("hides the model behind the tier on narrow screens only when there is a tier", () => {
    show({ preset: { tier: "deep", effort: "high" }, usage: [usage(opus, 1)] });
    expect(screen.getByText("claude-opus-5-6").className).toContain("@max-[480px]/comment:hidden");
  });

  it.each([
    ["the run is not in the list", null],
    ["the run recorded nothing", {}],
    ["the run is restricted", { restricted: true, usage: [usage(opus, 1)] }],
  ])("renders nothing when %s", (_name, task) => {
    expect(show(task).container.textContent).toBe("");
  });
});
