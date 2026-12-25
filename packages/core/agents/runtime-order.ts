import { queryOptions, useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { useWorkspaceId } from "../hooks";
import { workspaceKeys } from "../workspace/queries";
import type { Agent } from "../types";
import { RuntimeOrderSchema, type RuntimeOrder, type RuntimeOrderEntry } from "./runtime-order-schema";

export type { RuntimeOrder, RuntimeOrderEntry } from "./runtime-order-schema";

const runtimeOrderKey = (wsId: string, agentId: string) => ["agent-runtime-order", wsId, agentId] as const;

export const runtimeOrderOptions = (wsId: string, agentId: string) =>
  queryOptions({
    queryKey: runtimeOrderKey(wsId, agentId),
    queryFn: () => api.getAgentRuntimeOrder(agentId),
    // The server checks the machines every 30 seconds and sends no event for it.
    refetchInterval: 30_000,
  });

/** The order a list read carries; undefined when not sent or unreadable. */
export const listedRuntimeOrder = (agent: Agent): RuntimeOrder | undefined =>
  RuntimeOrderSchema.safeParse(agent.runtime_order).data;

/** Agents that keep this runtime as a backup and run somewhere else now. */
export const agentsBackedUpBy = (agents: Agent[], runtimeId: string): Agent[] =>
  agents.filter((agent) =>
    !agent.archived_at && agent.runtime_id !== runtimeId &&
    !!listedRuntimeOrder(agent)?.entries.some((entry) => entry.runtime_id === runtimeId));

export const newRuntimeOrderEntry = (
  runtimeId: string,
  settings: Partial<RuntimeOrderEntry> = {},
): RuntimeOrderEntry => ({
  runtime_id: runtimeId,
  model: "",
  thinking_level: "",
  service_tier: "",
  custom_args: [],
  blocked: "",
  since: "",
  keep_settings: false,
  ...settings,
});

export const agentRuntimeSettings = (agent: Agent) => ({
  model: agent.model ?? "",
  thinking_level: agent.thinking_level ?? "",
  service_tier: agent.service_tier ?? "",
  custom_args: agent.custom_args ?? [],
});

/** A list has to contain the runtime in use, so an empty one starts with it. */
export const startedRuntimeOrder = (agent: Agent, entries: RuntimeOrderEntry[]): RuntimeOrderEntry[] =>
  entries.length > 0
    ? entries
    : [newRuntimeOrderEntry(agent.runtime_id, { ...agentRuntimeSettings(agent), keep_settings: true })];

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
        qc.invalidateQueries({ queryKey: workspaceKeys.agents(wsId) }),
      ]),
  });
}

/**
 * What a surface outside the order editor says about an agent's order.
 * `nextId` is null while no automatic move can happen.
 */
export function runtimePlace(order: RuntimeOrder | undefined, runtimeId: string) {
  const entries = order?.entries ?? [];
  const current = entries.findIndex((entry) => entry.runtime_id === runtimeId);
  // A runtime picked by hand need not be listed; every entry then comes after it.
  const next = entries.slice(current + 1).find((entry) => !entry.blocked && entry.runtime_id !== runtimeId);
  const others = entries.filter((entry) => entry.runtime_id !== runtimeId);
  const backup = next ?? others.find((entry) => !entry.blocked) ?? others[0];
  const move = order?.last_move;
  const moved = !!move?.applied && move.to_runtime_id === runtimeId &&
    move.reason !== "manual" && move.reason !== "order_saved";
  return {
    hasBackup: entries.some((entry) => entry.runtime_id !== runtimeId),
    nextId: order?.enabled && !order.held ? next?.runtime_id ?? null : null,
    movedFromId: moved ? move.from_runtime_id : null,
    /** A backup to name even when no move is promised. */
    backupId: backup?.runtime_id ?? null,
  };
}
