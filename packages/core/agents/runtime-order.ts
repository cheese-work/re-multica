import { queryOptions, useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { useWorkspaceId } from "../hooks";
import { workspaceKeys } from "../workspace/queries";
import type { RuntimeOrderEntry } from "./runtime-order-schema";

export type { RuntimeOrder, RuntimeOrderEntry } from "./runtime-order-schema";

const runtimeOrderKey = (wsId: string, agentId: string) => ["agent-runtime-order", wsId, agentId] as const;

export const runtimeOrderOptions = (wsId: string, agentId: string) =>
  queryOptions({
    queryKey: runtimeOrderKey(wsId, agentId),
    queryFn: () => api.getAgentRuntimeOrder(agentId),
    // The server checks the machines every 30 seconds and sends no event for it.
    refetchInterval: 30_000,
  });

/** Replaces the whole list; an empty one turns the fallback off. */
export function useSaveRuntimeOrder(agentId: string) {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  return useMutation({
    mutationFn: (entries: RuntimeOrderEntry[]) =>
      api.updateAgentRuntimeOrder(agentId, entries.map((entry) => ({ keep_settings: true, ...entry }))),
    onSuccess: (order) => qc.setQueryData(runtimeOrderKey(wsId, agentId), order),
    onSettled: () =>
      Promise.all([
        qc.invalidateQueries({ queryKey: runtimeOrderKey(wsId, agentId) }),
        // Saving gives the agent the settings of the entry it is on.
        qc.invalidateQueries({ queryKey: workspaceKeys.agents(wsId) }),
      ]),
  });
}

/**
 * The workspace switch: on = move agents, off = only record the moves. The
 * server replaces `settings` as a whole, so the stored keys go along, read
 * fresh to keep a change made elsewhere.
 */
export function useSetRuntimeFallbackEnabled() {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  return useMutation({
    mutationFn: async (enabled: boolean) => {
      const workspace = (await api.listWorkspaces()).find((ws) => ws.id === wsId);
      if (!workspace) throw new Error("workspace not found");
      return api.updateWorkspace(wsId, { settings: { ...workspace.settings, runtime_fallback_enabled: enabled } });
    },
    onSettled: () =>
      Promise.all([
        qc.invalidateQueries({ queryKey: workspaceKeys.list() }),
        qc.invalidateQueries({ queryKey: ["agent-runtime-order", wsId] }),
      ]),
  });
}
