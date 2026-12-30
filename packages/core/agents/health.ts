import type { Agent, AgentTask } from "../types";

// Two signals that an agent will not work although its runtime is online.
// The CLI has a separate model check: server/cmd/multica/cmd_agent_model_check.go.

export type ModelWarning =
  | { kind: "unknown_provider"; provider: string }
  | { kind: "unlisted" }
  | { kind: "unverified" };

// Claude Code takes an alias for --model, but its list is keyed by the resolved id.
const CLAUDE_MODEL_ALIAS = /^(default|best|fable|opus|sonnet|haiku|opusplan)(\[[1-9]\d*[km]\])?$/;

// Claude Code accepts these full IDs even when its model list omits them.
const CLAUDE_UNLISTED_MODELS = new Set(["claude-opus-5-6", "claude-sonnet-5-6"]);

// These publish no list by design, so an empty one is not a failed check.
const PROVIDERS_WITHOUT_MODEL_LIST = new Set(["amp", "qwen", "droid"]);

/**
 * Judge a saved model against the model list of the agent's runtime. A warning
 * never blocks a save: no runtime promises a complete list (manual model ids
 * are supported, and Hermes leaves out a provider whose own list request failed).
 *
 * `provider` is the runtime's. `listed` is undefined when the list could not be
 * read.
 */
export function modelWarning(
  agent: Pick<Agent, "model" | "custom_args" | "has_custom_env" | "has_custom_hermes_home">,
  provider: string,
  listed: readonly { id: string }[] | undefined,
): ModelWarning | null {
  const { model } = agent;
  if (!model || (provider === "claude" && CLAUDE_MODEL_ALIAS.test(model))) return null;
  // The list is read without the agent's arguments or environment, so it says
  // nothing about an agent that selects its own CLI profile. An older backend
  // does not say which variables are set, so any of them might be HERMES_HOME.
  if (
    agent.custom_args?.some((a) => a === "-p" || a === "--profile" || a.startsWith("--profile=")) ||
    (provider === "hermes" && (agent.has_custom_hermes_home ?? agent.has_custom_env))
  ) {
    return { kind: "unverified" };
  }
  if (!listed) return { kind: "unverified" };
  if (!listed.length) {
    return PROVIDERS_WITHOUT_MODEL_LIST.has(provider) ? null : { kind: "unverified" };
  }
  if (listed.some(({ id }) => id === model || id.endsWith(`:${model}`) || id.endsWith(`/${model}`))) {
    return null;
  }
  if (provider === "claude" && CLAUDE_UNLISTED_MODELS.has(model.replace(/\[1m\]$/, ""))) {
    return null;
  }
  // `custom:<name>:<model>` names a provider from the runtime profile. Hermes
  // sends an unknown name to its default custom endpoint, which rejects it.
  const named = /^custom:[^:]+(?=:.)/i.exec(model)?.[0];
  if (named && !listed.some(({ id }) => id.toLowerCase().startsWith(`${named.toLowerCase()}:`))) {
    return { kind: "unknown_provider", provider: named };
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
