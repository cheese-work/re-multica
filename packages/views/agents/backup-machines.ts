import { newRuntimeOrderEntry } from "@multica/core/agents/runtime-order";
import { isRuntimeUsableForUser } from "@multica/core/runtimes";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { runtimeMachineId } from "../runtimes/components/runtime-machines";

/** Runtimes on other machines that could take over from `current` now, with the same tool. */
export const backupCandidates = (runtimes: AgentRuntime[], current: AgentRuntime, currentUserId: string | null) =>
  runtimes.filter(
    (runtime) =>
      runtime.provider === current.provider &&
      runtimeMachineId(runtime) !== runtimeMachineId(current) &&
      runtime.status === "online" &&
      !runtime.paused_at &&
      isRuntimeUsableForUser(runtime, currentUserId),
  );

/**
 * The same tool runs there, so the model settings carry over. Arguments can
 * hold paths and credentials of one machine, so they do not.
 */
export const backupEntry = (agent: Agent, runtimeId: string) =>
  newRuntimeOrderEntry(runtimeId, {
    keep_settings: true,
    model: agent.model ?? "",
    thinking_level: agent.thinking_level ?? "",
    service_tier: agent.service_tier ?? "",
  });
