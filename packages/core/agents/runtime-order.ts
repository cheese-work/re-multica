import { queryOptions } from "@tanstack/react-query";
import { api } from "../api";

export type { RuntimeOrder, RuntimeOrderEntry } from "./runtime-order-schema";

const runtimeOrderKey = (wsId: string, agentId: string) => ["agent-runtime-order", wsId, agentId] as const;

export const runtimeOrderOptions = (wsId: string, agentId: string) =>
  queryOptions({
    queryKey: runtimeOrderKey(wsId, agentId),
    queryFn: () => api.getAgentRuntimeOrder(agentId),
    // The server checks the machines every 30 seconds and sends no event for it.
    refetchInterval: 30_000,
  });
