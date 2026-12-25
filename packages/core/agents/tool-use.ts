import { queryOptions } from "@tanstack/react-query";
import { api } from "../api";

export const agentToolUseOptions = (wsId: string, agentId: string) =>
  queryOptions({
    queryKey: ["agent-tool-use", wsId, agentId] as const,
    queryFn: () => api.getAgentToolUse(agentId),
  });
