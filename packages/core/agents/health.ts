import type { AgentTask } from "../types";

// Two signals that an agent will not work although its runtime is online.
// The CLI applies the same model rule: server/cmd/multica/cmd_agent_model_check.go.

export type ModelWarning =
  | { kind: "unknown_provider"; provider: string }
  | { kind: "unlisted" }
  | { kind: "unverified" };

/**
 * Judge a saved model against the model list of the agent's runtime. A warning
 * never blocks a save: no runtime promises a complete list (manual model ids
 * are supported, and Hermes leaves out a provider whose own list request failed).
 *
 * `listed` is undefined when the list could not be read.
 */
export function modelWarning(
  model: string,
  listed: readonly { id: string }[] | undefined,
  customArgs: readonly string[] = [],
): ModelWarning | null {
  if (!model) return null;
  // The list is read without the agent's arguments, so it says nothing about
  // an agent that selects its own CLI profile.
  if (customArgs.some((a) => a === "-p" || a === "--profile" || a.startsWith("--profile="))) {
    return { kind: "unverified" };
  }
  if (!listed?.length) return { kind: "unverified" };
  if (listed.some(({ id }) => id === model || id.endsWith(`:${model}`) || id.endsWith(`/${model}`))) {
    return null;
  }
  // `custom:<name>:<model>` names a provider from the runtime profile. Hermes
  // sends an unknown name to its default custom endpoint, which rejects it.
  const provider = /^custom:[^:]+(?=:.)/i.exec(model)?.[0];
  if (provider && !listed.some(({ id }) => id.toLowerCase().startsWith(`${provider.toLowerCase()}:`))) {
    return { kind: "unknown_provider", provider };
  }
  return { kind: "unlisted" };
}

export interface ProviderFailureStreak {
  runs: number;
  /** `failure_reason` shared by every run in the streak. */
  reason: string;
  /** Error text of the newest run. */
  error: string;
  /** `completed_at` of the oldest run in the streak. */
  since: string;
  /** Every loaded outcome is in the streak, so older pages may extend it. */
  reachesEnd: boolean;
}

// Cancel is a procedural signal, not an outcome: it must not hide a failure.
const CANCELLATION_REASONS = new Set(["cancelled", "manual", "user_cancelled"]);

/** The newest finished runs, when two or more failed with one provider error. */
export function providerFailureStreak(tasks: readonly AgentTask[]): ProviderFailureStreak | null {
  const outcomes = tasks
    .filter(
      (t) =>
        t.completed_at &&
        (t.status === "completed" || (t.status === "failed" && !CANCELLATION_REASONS.has(t.failure_reason ?? ""))),
    )
    .sort((a, b) => Date.parse(b.completed_at!) - Date.parse(a.completed_at!));
  const newest = outcomes[0];
  const reason = newest?.status === "failed" ? (newest.failure_reason ?? "") : "";
  if (
    !reason.startsWith("agent_error.provider_") &&
    reason !== "agent_error.model_not_found_or_unavailable"
  ) {
    return null;
  }
  // A content filter rejects one prompt; it says nothing about the agent.
  if (reason === "agent_error.provider_content_filter") return null;
  const end = outcomes.findIndex((t) => t.status !== "failed" || t.failure_reason !== reason);
  const runs = end === -1 ? outcomes.length : end;
  if (runs < 2) return null;
  return {
    runs,
    reason,
    error: newest!.error ?? "",
    since: outcomes[runs - 1]!.completed_at!,
    reachesEnd: end === -1,
  };
}
