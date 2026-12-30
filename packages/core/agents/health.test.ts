// @vitest-environment node

import { describe, expect, it } from "vitest";
import type { AgentTask } from "../types";
import { modelWarning, providerFailureStreak } from "./health";

// A Hermes profile that defines one named provider.
const listed = [{ id: "custom:alpha:model-a" }, { id: "custom:alpha:model-b" }];

function warn(
  model: string,
  models: { id: string }[] | undefined,
  { provider = "hermes", ...agent }: Partial<Parameters<typeof modelWarning>[0]> & { provider?: string } = {},
) {
  return modelWarning({ custom_args: [], ...agent, model }, provider, models);
}

describe("modelWarning", () => {
  it("names a provider the runtime does not have", () => {
    expect(warn("custom:beta:model-a", listed)).toEqual({
      kind: "unknown_provider",
      provider: "custom:beta",
    });
  });

  it("accepts a listed model, with or without its provider", () => {
    expect(warn("custom:alpha:model-a", listed)).toBeNull();
    expect(warn("model-b", listed)).toBeNull();
    expect(warn("", listed)).toBeNull();
  });

  it("does not blame the provider for an unlisted model it has", () => {
    expect(warn("custom:ALPHA:model-z", listed)).toEqual({ kind: "unlisted" });
    expect(warn("model-z", listed)).toEqual({ kind: "unlisted" });
  });

  it("cannot judge without a list or with an agent-selected profile", () => {
    const unverified = { kind: "unverified" };
    expect(warn("custom:beta:model-a", undefined)).toEqual(unverified);
    expect(warn("custom:beta:model-a", [])).toEqual(unverified);
    expect(warn("custom:beta:model-a", listed, { custom_args: ["--profile", "other"] })).toEqual(unverified);
    // HERMES_HOME selects a profile too: neither a warning nor a pass holds.
    for (const model of ["custom:beta:model-a", "custom:alpha:model-a"]) {
      expect(warn(model, listed, { has_custom_env: true, has_custom_hermes_home: true })).toEqual(unverified);
    }
  });

  it("reads HERMES_HOME only where it applies", () => {
    const unknown = { kind: "unknown_provider", provider: "custom:beta" };
    const apiKeyOnly = { has_custom_env: true, has_custom_hermes_home: false };
    expect(warn("custom:beta:model-a", listed, apiKeyOnly)).toEqual(unknown);
    expect(warn("custom:beta:model-a", listed, { provider: "pi", has_custom_hermes_home: true })).toEqual(unknown);
    // An older backend sends only has_custom_env.
    expect(warn("custom:beta:model-a", listed, { has_custom_env: true })).toEqual({ kind: "unverified" });
  });

  it("accepts a Claude alias, which the list never names", () => {
    const claude = [{ id: "claude-sonnet-5-6" }];
    for (const alias of ["sonnet", "opus[1m]", "haiku", "default"]) {
      expect(warn(alias, claude, { provider: "claude" })).toBeNull();
    }
    expect(warn("sonet", claude, { provider: "claude" })).toEqual({ kind: "unlisted" });
    expect(warn("sonnet", claude)).toEqual({ kind: "unlisted" });
  });

  const claudeModels = [
    { id: "claude-opus-5-5" },
    { id: "claude-fable-5-2" },
    { id: "claude-sonnet-5-5" },
    { id: "claude-haiku-5-5" },
  ];

  it.each([
    "claude-opus-5-6",
    "claude-opus-5-6[1m]",
    "claude-sonnet-5-6",
    "claude-sonnet-5-6[1m]",
  ])("accepts %s outside the model list only on Claude", (model) => {
    expect(warn(model, claudeModels, { provider: "claude" })).toBeNull();
    expect(warn(model, listed)).toEqual({ kind: "unlisted" });
  });

  it("still warns about unknown Claude model ids", () => {
    expect(warn("claude-opus-9-9", claudeModels, { provider: "claude" })).toEqual({ kind: "unlisted" });
  });

  it("stays quiet for a runtime that publishes no list", () => {
    for (const provider of ["amp", "qwen", "droid"]) {
      expect(warn("model-a", [], { provider })).toBeNull();
      expect(warn("model-a", undefined, { provider })).toEqual({ kind: "unverified" });
    }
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
