"use client";

import { useState, type ComponentProps } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { runtimeOrderOptions, runtimePlace } from "@multica/core/agents/runtime-order";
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
