"use client";

import { useCallback, useRef, useState, type ComponentProps } from "react";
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
export function runtimeNames(runtimes: AgentRuntime[], groupByHost = false) {
  return new Map(buildRuntimeMachines(runtimes, { now: Date.now(), currentUserId: null, groupByHost })
    .flatMap((machine) => machine.runtimes.map((runtime) => [runtime.id, {
      short: machine.id.startsWith("host:") ? machine.title : runtime.custom_name?.trim() || machine.title.split(".")[0] || machine.title,
      machineId: machine.id,
      runtime,
      full: runtimeDisplayLabel(runtime),
      provider: runtime.provider,
    }] as const)));
}

export type RuntimeNames = ReturnType<typeof runtimeNames>;

type RuntimeName = NonNullable<ReturnType<RuntimeNames["get"]>>;

export const toolOn = (name: RuntimeName) => `${providerDisplayName(name.provider)} · ${name.short}`;

/**
 * A row's name for what runs now. The tool comes first so it survives a narrow
 * column; the machine is added only when there is more than one to tell apart.
 */
export function runtimeLabel(names: RuntimeNames, id: string) {
  const name = names.get(id);
  if (!name) return null;
  const machines = new Set([...names.values()].map((other) => other.short));
  return machines.size > 1 ? toolOn(name) : providerDisplayName(name.provider);
}

/**
 * A list row for one runtime: the tool as the title, the machine below. Two of
 * the same tool on one machine take the runtime's own name instead.
 */
export function runtimeRow(names: RuntimeNames, id: string) {
  const name = names.get(id);
  if (!name) return null;
  const shared = [...names.values()].some(
    (other) => other !== name && other.provider === name.provider && other.short === name.short,
  );
  return { title: providerDisplayName(name.provider), detail: shared ? name.full : name.short };
}

/** Names another runtime as seen from `hereId`: the machine only if it differs. */
function nameFrom(names: RuntimeNames, hereId: string, id: string) {
  const here = names.get(hereId);
  const other = names.get(id);
  if (!other) return null;
  if (other.short !== here?.short) return toolOn(other);
  return other.provider === here.provider ? other.full : providerDisplayName(other.provider);
}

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
    const { hasBackup, nextId, backupId, movedFromId } = runtimePlace(order, agent.runtime_id);
    if (quiet && !hasBackup && !movedFromId) return null;
    const nameOf = (id: string) =>
      nameFrom(names, agent.runtime_id, id) ?? t(($) => $.runtime_order.unknown_runtime);
    const note = [
      movedFromId && t(($) => $.runtime_order.place.list_moved, { name: nameOf(movedFromId) }),
      !hasBackup && t(($) => $.runtime_order.place.list_none),
      hasBackup && order.held && t(($) => $.runtime_order.place.list_held),
      // A hold promises no move, so the backup is named without saying "next".
      order.held && backupId && t(($) => $.runtime_order.place.list_backup, { name: nameOf(backupId) }),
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
  const names = runtimeNames(runtimes);
  const nameOf = (id: string) =>
    nameFrom(names, agent.runtime_id, id) ?? t(($) => $.runtime_order.unknown_runtime);
  const current = names.get(agent.runtime_id);
  const lines = [
    movedFromId && t(($) => $.runtime_order.place.moved, { from: nameOf(movedFromId) }),
    detail && nextId && t(($) => $.runtime_order.place.next, { name: nameOf(nextId) }),
    detail && order.held && t(($) => $.runtime_order.state_held),
    detail && !order.enabled && t(($) => $.runtime_order.state_off),
    !detail && hasBackup && t(($) => $.runtime_order.place.settings, {
      name: current ? toolOn(current) : t(($) => $.runtime_order.unknown_runtime),
    }),
  ].filter((line): line is string => !!line);
  return lines.map((line) => (
    <p key={line} className="text-caption text-muted-foreground">{line}</p>
  ));
}

/**
 * The current runtime's name when the agent has a backup, for a warning that
 * holds on this runtime only. Null otherwise.
 */
export function useBackedRuntimeName(agent: Agent, runtime: AgentRuntime | null, canManage: boolean) {
  const { data: order } = useRuntimeOrder(agent, canManage);
  if (!runtime || !runtimePlace(order, agent.runtime_id).hasBackup) return null;
  const name = runtimeNames([runtime]).get(runtime.id);
  return name ? toolOn(name) : null;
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
 * automatic moves, and arguments from another provider may need to be cleared.
 */
export function AgentRuntimePicker({
  agent,
  canEdit,
  onChange,
  ...props
}: Omit<ComponentProps<typeof RuntimePicker>, "value" | "onChange"> & {
  agent: Agent;
  onChange: (runtimeId: string, customArgs?: string[]) => void | Promise<void>;
}) {
  const { t } = useT("agents");
  const qc = useQueryClient();
  const { data: order, isLoading, isError } = useRuntimeOrder(agent, !!canEdit);
  const cancelRef = useRef<HTMLButtonElement>(null);
  const [picked, setPicked] = useState<{
    from: string;
    to: string;
    holds: boolean;
    warnAboutArgs: boolean;
    open: boolean;
  } | null>(null);
  const open = !!picked?.open && picked.from === agent.runtime_id && !!canEdit;
  const close = () => setPicked((current) => current && { ...current, open: false });
  const apply = async (runtimeId: string, clearArgs = false) => {
    try {
      await (clearArgs ? onChange(runtimeId, []) : onChange(runtimeId));
    } catch {
      // The caller restores the saved values and shows the update error.
      return;
    }
    await qc.invalidateQueries({ queryKey: runtimeOrderOptions(agent.workspace_id, agent.id).queryKey });
  };
  const confirm = (clearArgs = false) => {
    if (!open || !picked) return;
    close();
    void apply(picked.to, clearArgs);
  };
  const customArgs = agent.custom_args ?? [];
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
          const fromProvider = props.runtimes.find((runtime) => runtime.id === agent.runtime_id)?.provider;
          const toProvider = props.runtimes.find((runtime) => runtime.id === id)?.provider;
          const warnAboutArgs = customArgs.length > 0 && fromProvider !== toProvider;
          if (holds || warnAboutArgs) {
            setPicked({ from: agent.runtime_id, to: id, holds, warnAboutArgs, open: true });
          } else {
            void apply(id);
          }
        }}
      />
      <AlertDialog open={open} onOpenChange={(next) => !next && close()}>
        <AlertDialogContent initialFocus={cancelRef}>
          <AlertDialogHeader>
            <AlertDialogTitle>{t(($) => $.runtime_order.place.confirm_title)}</AlertDialogTitle>
            <AlertDialogDescription className="space-y-2">
              {picked?.warnAboutArgs && (
                <span className="block">{t(($) => $.runtime_order.place.args_warning)}</span>
              )}
              {picked?.holds && (
                <span className="block">{t(($) => $.runtime_order.place.confirm_effect)}</span>
              )}
            </AlertDialogDescription>
          </AlertDialogHeader>
          {canEdit && picked?.warnAboutArgs && customArgs.length > 0 && (
            <div
              role="region"
              aria-label={t(($) => $.tab_body.custom_args.arguments_label)}
              tabIndex={0}
              className="max-h-32 overflow-y-auto overscroll-contain rounded-md bg-muted px-3 py-2"
            >
              <ol className="list-decimal space-y-1 ps-5 text-caption">
                {customArgs.map((arg, index) => (
                  <li key={index}>
                    <code className="whitespace-pre-wrap break-all font-mono" translate="no">{arg}</code>
                  </li>
                ))}
              </ol>
            </div>
          )}
          <AlertDialogFooter className="sm:flex-wrap">
            <AlertDialogCancel ref={cancelRef}>{t(($) => $.inspector.cancel)}</AlertDialogCancel>
            {picked?.warnAboutArgs ? (
              <>
                <Button variant="outline" onClick={() => confirm()}>{t(($) => $.runtime_order.place.switch_keep_args)}</Button>
                <Button onClick={() => confirm(true)}>{t(($) => $.runtime_order.place.switch_clear_args)}</Button>
              </>
            ) : (
              <Button onClick={() => confirm()}>{t(($) => $.runtime_order.place.confirm)}</Button>
            )}
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}
