"use client";

import { useCallback, useState, type ComponentProps } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { listedRuntimeOrder, runtimeOrderOptions, runtimePlace } from "@multica/core/agents/runtime-order";
import { providerDisplayName, runtimeDisplayLabel, runtimeListOptions } from "@multica/core/runtimes";
import { agentListOptions } from "@multica/core/workspace/queries";
import type { Agent, AgentRuntime } from "@multica/core/types";
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@multica/ui/components/ui/alert-dialog";
import { Button } from "@multica/ui/components/ui/button";
import { useT } from "../../i18n";
import { buildRuntimeMachines } from "../../runtimes/components/runtime-machines";
import { RuntimePicker } from "./inspector/runtime-picker";

// Where an agent runs, for every surface besides the Where it runs section and
// the order editor. runtime-surfaces.test.ts keeps those surfaces on this file.

/** `short` tells list rows apart; `full` is for hover. */
export function runtimeNames(runtimes: AgentRuntime[]) {
  return new Map(buildRuntimeMachines(runtimes, { now: Date.now(), currentUserId: null })
    .flatMap((machine) => machine.runtimes.map((runtime) => [runtime.id, {
      short: runtime.custom_name?.trim() || machine.title.split(".")[0] || machine.title,
      full: runtimeDisplayLabel(runtime),
      provider: runtime.provider,
    }] as const)));
}

export type RuntimeNames = ReturnType<typeof runtimeNames>;

/**
 * What a row says beyond "what runs now": where it moved from, whether it is
 * held, and the next backup. Null when the order was not sent. `quiet` drops
 * agents with nothing to add, for surfaces outside the agent list.
 */
export function useDescribeRuntimePlace() {
  const { t } = useT("agents");
  return useCallback((agent: Agent, names: RuntimeNames, quiet = false) => {
    const order = listedRuntimeOrder(agent);
    if (!order || !agent.runtime_id) return null;
    const { hasBackup, nextId, movedFromId } = runtimePlace(order, agent.runtime_id);
    if (quiet && !hasBackup && !movedFromId) return null;
    const here = names.get(agent.runtime_id);
    // Two tools on one machine share the short name, so the tool is named too.
    const nameOf = (id: string) => {
      const other = names.get(id);
      if (!other) return t(($) => $.runtime_order.unknown_runtime);
      return other.short === here?.short ? `${providerDisplayName(other.provider)} · ${other.short}` : other.short;
    };
    const note = [
      movedFromId && t(($) => $.runtime_order.place.list_moved, { name: nameOf(movedFromId) }),
      !hasBackup && t(($) => $.runtime_order.place.list_none),
      hasBackup && order.held && t(($) => $.runtime_order.place.list_held),
      hasBackup && !order.held && !order.enabled && t(($) => $.runtime_order.place.list_off),
      nextId && t(($) => $.runtime_order.place.list_next, { name: nameOf(nextId) }),
      hasBackup && !order.held && order.enabled && !nextId && t(($) => $.runtime_order.place.list_unready),
    ].filter(Boolean).join(" · ");
    const nextModel = order.entries.find((entry) => entry.runtime_id === nextId)?.model;
    return { note, nextModel: nextModel && nextModel !== agent.model ? nextModel : null };
  }, [t]);
}

/** The list's copy of an agent; reads of one agent do not carry the order. */
function useListedAgent(agent: Agent) {
  const { data } = useQuery(agentListOptions(agent.workspace_id));
  return data?.find((item) => item.id === agent.id) ?? agent;
}

export const useListedOrder = (agent: Agent) => listedRuntimeOrder(useListedAgent(agent));

/** The row note for a place that holds one agent and no runtime names. */
export function useListedRuntimeNote(agent: Agent) {
  const listed = useListedAgent(agent);
  const { data: runtimes = [] } = useQuery(runtimeListOptions(agent.workspace_id));
  return useDescribeRuntimePlace()(listed, runtimeNames(runtimes), true)?.note || null;
}

/** The agent page's condition for showing Where it runs. */
export const showsWhereItRuns = (agent: Agent, runtime: AgentRuntime | null, canEdit: boolean) =>
  canEdit && !agent.archived_at && !!runtime && runtime.provider !== "qoder_cloud";

/** The order is only readable by people who can manage the agent. */
function useRuntimeOrder(agent: Agent, enabled: boolean) {
  return useQuery({ ...runtimeOrderOptions(agent.workspace_id, agent.id), enabled });
}

/**
 * Lines saying what the order does to the value shown next to them. `detail`
 * is for surfaces that have no Where it runs section: it adds what comes next
 * and why nothing would. Agents with no backup get no lines.
 */
export function RuntimePlaceNote({
  agent,
  runtimes,
  canManage,
  detail = false,
}: {
  agent: Agent;
  runtimes: AgentRuntime[];
  canManage: boolean;
  detail?: boolean;
}) {
  const { t } = useT("agents");
  const { data: order } = useRuntimeOrder(agent, canManage);
  const { hasBackup, nextId, movedFromId } = runtimePlace(order, agent.runtime_id);
  if (!order || (!hasBackup && !movedFromId)) return null;
  const nameOf = (id: string) =>
    buildRuntimeMachines(runtimes, { now: Date.now(), currentUserId: null })
      .find((machine) => machine.runtimes.some((r) => r.id === id))?.title ??
    t(($) => $.runtime_order.unknown_runtime);
  const lines = [
    movedFromId && t(($) => $.runtime_order.place.moved, { from: nameOf(movedFromId) }),
    detail && nextId && t(($) => $.runtime_order.place.next, { name: nameOf(nextId) }),
    detail && order.held && t(($) => $.runtime_order.state_held),
    detail && !order.enabled && t(($) => $.runtime_order.state_off),
    !detail && hasBackup && t(($) => $.runtime_order.place.settings, { name: nameOf(agent.runtime_id) }),
  ].filter((line): line is string => !!line);
  return lines.map((line) => (
    <p key={line} className="text-caption text-muted-foreground">{line}</p>
  ));
}

/**
 * The properties panel's one line under Model and Thinking: with a backup in
 * the order, they are this runtime's. Aligned with the panel's value column.
 */
export function RuntimeSettingsNote({ agent, canManage }: { agent: Agent; canManage: boolean }) {
  const { t } = useT("agents");
  const { data: order } = useRuntimeOrder(agent, canManage);
  if (!order || order.entries.length <= 1) return null;
  return (
    <p className="truncate pl-23.5 text-caption text-muted-foreground">
      {t(($) => $.runtime_order.place.settings_short)}
    </p>
  );
}

/**
 * The runtime picker for an existing agent. Changing the runtime by hand holds
 * automatic moves, so an agent with an order asks first.
 */
export function AgentRuntimePicker({
  agent,
  canEdit,
  onChange,
  ...props
}: Omit<ComponentProps<typeof RuntimePicker>, "value"> & { agent: Agent }) {
  const { t } = useT("agents");
  const qc = useQueryClient();
  const { data: order, isLoading, isError } = useRuntimeOrder(agent, !!canEdit);
  const [picked, setPicked] = useState<string | null>(null);
  const apply = async (runtimeId: string) => {
    setPicked(null);
    await onChange(runtimeId);
    await qc.invalidateQueries({ queryKey: runtimeOrderOptions(agent.workspace_id, agent.id).queryKey });
  };
  // An order that failed to load may exist, so that asks too.
  const holds = order ? order.entries.length > 0 && !order.held : isError;
  return (
    <>
      <RuntimePicker
        {...props}
        value={agent.runtime_id}
        canEdit={canEdit && !isLoading}
        onChange={(id) => {
          if (id === agent.runtime_id) return;
          if (holds) setPicked(id);
          else void apply(id);
        }}
      />
      <AlertDialog open={picked !== null} onOpenChange={(open) => !open && setPicked(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t(($) => $.runtime_order.place.confirm_title)}</AlertDialogTitle>
            <AlertDialogDescription>{t(($) => $.runtime_order.place.confirm_effect)}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t(($) => $.inspector.cancel)}</AlertDialogCancel>
            <Button onClick={() => picked && void apply(picked)}>{t(($) => $.runtime_order.place.confirm)}</Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}
