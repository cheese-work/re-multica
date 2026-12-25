// @vitest-environment node

import { describe, expect, it } from "vitest";
import type { AgentTask } from "../types";
import { modelWarning, providerFailureStreak } from "./health";

// A Hermes profile that defines one named provider.
const listed = [{ id: "custom:alpha:model-a" }, { id: "custom:alpha:model-b" }];

describe("modelWarning", () => {
  it("names a provider the runtime does not have", () => {
    expect(modelWarning("custom:beta:model-a", listed)).toEqual({
      kind: "unknown_provider",
      provider: "custom:beta",
    });
  });

  it("accepts a listed model, with or without its provider", () => {
    expect(modelWarning("custom:alpha:model-a", listed)).toBeNull();
    expect(modelWarning("model-b", listed)).toBeNull();
    expect(modelWarning("", listed)).toBeNull();
  });

  it("does not blame the provider for an unlisted model it has", () => {
    expect(modelWarning("custom:ALPHA:model-z", listed)).toEqual({ kind: "unlisted" });
    expect(modelWarning("model-z", listed)).toEqual({ kind: "unlisted" });
  });

  it("cannot judge without a list or with an agent-selected profile", () => {
    expect(modelWarning("custom:beta:model-a", undefined)).toEqual({ kind: "unverified" });
    expect(modelWarning("custom:beta:model-a", [])).toEqual({ kind: "unverified" });
    expect(modelWarning("custom:beta:model-a", listed, ["--profile", "other"])).toEqual({
      kind: "unverified",
    });
  });
});

function run(hour: number, status: AgentTask["status"], failure_reason = "", error: string | null = null) {
  return {
    status,
    failure_reason,
    error,
    completed_at: `2026-01-01T${String(hour).padStart(2, "0")}:00:00Z`,
  } as AgentTask;
}

const serverError = "agent_error.provider_server_error";

describe("providerFailureStreak", () => {
  it("reports the newest runs that failed with one provider error", () => {
    const tasks = [
      run(1, "completed"),
      run(3, "failed", serverError, "older"),
      run(5, "failed", serverError, "newest"),
      // Neither a cancel nor an active run ends the streak.
      run(4, "cancelled"),
      { status: "running", completed_at: null } as AgentTask,
    ];
    expect(providerFailureStreak(tasks)).toEqual({
      runs: 2,
      reason: serverError,
      error: "newest",
      since: "2026-01-01T03:00:00Z",
      reachesEnd: false,
    });
  });

  it("stays quiet after a success, one failure, mixed errors, or a task error", () => {
    const failed = run(2, "failed", serverError);
    expect(providerFailureStreak([failed, failed, run(3, "completed")])).toBeNull();
    expect(providerFailureStreak([failed, run(1, "completed")])).toBeNull();
    expect(providerFailureStreak([failed, run(1, "failed", "agent_error.provider_network")])).toBeNull();
    expect(
      providerFailureStreak([
        run(1, "failed", "agent_error.process_failure"),
        run(2, "failed", "agent_error.process_failure"),
      ]),
    ).toBeNull();
  });
});
