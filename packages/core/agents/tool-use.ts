import { queryOptions } from "@tanstack/react-query";
import { api } from "../api";
import type { AgentSkillRef } from "../types";

export function agentToolUseOptions(wsId: string, agentId: string, skills: readonly AgentSkillRef[]) {
  // The response projects current bindings. A refreshed agent must fetch the matching projection.
  const bindings = skills
    .map(({ id, name, enabled, restricted }) => [id, name, enabled !== false, restricted === true] as const)
    .sort(([a], [b]) => a.localeCompare(b));
  return queryOptions({
    queryKey: ["agent-tool-use", wsId, agentId, bindings] as const,
    queryFn: () => api.getAgentToolUse(agentId),
  });
}
