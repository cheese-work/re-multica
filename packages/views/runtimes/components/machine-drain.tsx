"use client";

import { useId } from "react";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { runtimeOrderOptions, startedRuntimeOrder, useSaveRuntimeOrder } from "@multica/core/agents/runtime-order";
import type { MachineRun } from "@multica/core/api/schemas";
import { useAuthStore } from "@multica/core/auth";
import { issueRouteRef, useCurrentWorkspace, useWorkspacePaths } from "@multica/core/paths";
import { useAgentPermissions } from "@multica/core/permissions";
import { useDrainMachine } from "@multica/core/runtimes/mutations";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { agentListOptions } from "@multica/core/workspace/queries";
import { Button } from "@multica/ui/components/ui/button";
import { backupCandidates, backupEntry } from "../../agents/backup-machines";
import { useT } from "../../i18n";
import { ObjectSectionCard } from "../../layout/object-page";
import { AppLink } from "../../navigation";
import { buildRuntimeMachines } from "./runtime-machines";

/** A drain would still ask this run to move. */
export const canMove = (run: MachineRun) => run.state === "running" && !run.stays_reason;

/** Pause the machine and hand its runs to backup machines in one click, with the effect stated under it. */
export function DrainMachineButton({
  wsId,
  runtimeId,
  disabled,
  daemon = false,
}: {
  wsId: string;
  runtimeId: string;
  disabled: boolean;
  daemon?: boolean;
}) {
  const { t } = useT("runtimes");
  const drain = useDrainMachine(wsId);
  const effectId = useId();
  return (
    <>
      <Button
        size="sm"
        aria-describedby={effectId}
        disabled={disabled || drain.isPending}
        onClick={() =>
          void drain.mutateAsync({ runtimeId }).catch(() => toast.error(t(($) => daemon ? $.sandbox.daemon_drain_failed : $.machine.drain.failed)))
        }
      >
        {t(($) => $.machine.drain.drain)}
      </Button>
      <p id={effectId} className="basis-full text-muted-foreground sm:text-right">
        {t(($) => daemon ? $.sandbox.daemon_drain_effect : $.machine.drain.effect)}
      </p>
    </>
  );
}

/** Each run on the machine, where it would go, and how far it is. */
export function MachineRuns({
  wsId,
  runtimeId,
  runs,
  paused,
  daemon = false,
}: {
  wsId: string;
  /** Any runtime of the machine that the viewer may edit. */
  runtimeId: string;
  runs: MachineRun[];
  paused: boolean;
  daemon?: boolean;
}) {
  const { t } = useT("runtimes");
  const { data: runtimes = [] } = useQuery(runtimeListOptions(wsId));
  const { data: agents = [] } = useQuery(agentListOptions(wsId));
  const groupId = useId();
  const machines = buildRuntimeMachines(runtimes, { now: Date.now() });

  const nameOf = (runtimeId: string | null) =>
    machines.find((machine) => machine.runtimes.some(({ id }) => id === runtimeId))?.title ??
    t(($) => $.machine.drain.other_machine);

  const statusOf = (run: MachineRun): [string, string?] => {
    const name = nameOf(run.backup_runtime_id);
    switch (run.state) {
      case "moved":
        return [t(($) => $.machine.drain.moved, { name })];
      case "moving":
        return [t(($) => $.machine.drain.moving, { name }), t(($) => $.machine.drain.moving_detail)];
      case "finished":
        return [t(($) => $.machine.drain.finished)];
    }
    const here = paused ? t(($) => $.machine.drain.finishing) : t(($) => $.machine.drain.running);
    return [here, run.stays_reason ? undefined : t(($) => $.machine.drain.backup, { name })];
  };

  const reasonOf = (reason: string) => {
    switch (reason) {
      case "no_backup":
        return t(($) => $.machine.drain.stays_no_backup);
      case "not_an_issue":
        return t(($) => $.machine.drain.stays_not_an_issue);
      case "follow_up":
        return t(($) => $.machine.drain.stays_follow_up);
      case "no_access":
        return t(($) => $.machine.drain.stays_no_access);
      case "project_folder":
        return t(($) => $.machine.drain.stays_project_folder);
      default:
        return t(($) => $.machine.drain.stays_cannot_steer);
    }
  };

  const byReason = new Map<string, MachineRun[]>([["no_backup", []]]);
  for (const run of runs) {
    const reason = run.state === "running" ? run.stays_reason : "";
    const group = byReason.get(reason);
    if (group) group.push(run);
    else byReason.set(reason, [run]);
  }
  const oneOff: MachineRun[] = [];
  const shared: [string, MachineRun[]][] = [];
  for (const [reason, group] of byReason) {
    if (!reason || reason === "no_backup") continue;
    if (group.length === 1) oneOff.push(...group);
    else shared.push([reason, group]);
  }
  const groups: [string | null, MachineRun[]][] = [
    ["no_backup", byReason.get("no_backup") ?? []],
    [null, oneOff],
    ...shared,
    ["", byReason.get("") ?? []],
  ];

  return (
    <ObjectSectionCard className="@container">
      <div aria-label={t(($) => daemon ? $.sandbox.daemon_runs : $.machine.drain.runs_label)} role="region" className="divide-y">
        {groups.map(([reason, group]) => {
          if (!group.length) return null;
          const noBackup = reason === "no_backup";
          const groupKey = reason == null ? "other" : `reason-${reason}`;
          const headingId = `${groupId}-${groupKey}`;
          const title = reason
            ? reasonOf(reason)
            : reason == null
              ? t(($) => $.machine.drain.group_other_staying)
              : t(($) => $.machine.drain.group_backup_or_settled);
          const count = reason
            ? t(($) => $.machine.drain.affected, { count: group.length })
            : t(($) => $.machine.drain.run_count, { count: group.length });
          const effectId = `${headingId}-move`;
          const settingsShown = new Set<string>();
          return (
            <div key={groupKey} className="group">
              <div className="bg-muted px-3 py-2 text-caption">
                <h3 id={headingId} className="font-medium">{title}</h3>
                <p className="text-muted-foreground">{count}</p>
                {noBackup && (
                  <p id={effectId} className="hidden text-muted-foreground group-has-[[data-move-run]]:block">
                    {t(($) => $.machine.drain.move_effect)}
                  </p>
                )}
              </div>
              <ul aria-labelledby={headingId} className="divide-y">
                {group.map((run) => {
                  const [status, detail] = statusOf(run);
                  const rowDetail = reason == null ? reasonOf(run.stays_reason) : detail;
                  const agent = agents.find(({ id }) => id === run.agent_id);
                  const showSettings = noBackup && !!agent && !settingsShown.has(run.agent_id);
                  if (showSettings) settingsShown.add(run.agent_id);
                  const identityId = `${groupId}-run-${run.task_id}`;
                  return (
                    <li key={run.task_id} className="grid gap-x-4 gap-y-1.5 px-3 py-2 text-caption @2xl:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_minmax(0,1fr)] @2xl:items-center">
                      <RunName id={identityId} run={run} agentName={agent?.name} />
                      <div className="min-w-0">
                        <p>{status}</p>
                        {rowDetail && <p className="text-muted-foreground">{rowDetail}</p>}
                      </div>
                      {noBackup && agent && (
                        <div className="flex flex-wrap items-center gap-x-3">
                          {showSettings && (
                            <BackupSettingsLink wsId={wsId} agent={agent} identityId={identityId} />
                          )}
                          {paused && (
                            <MoveRun wsId={wsId} runtimeId={runtimeId} taskId={run.task_id} agent={agent} runtimes={runtimes} nameOf={nameOf} effectId={effectId} identityId={identityId} />
                          )}
                        </div>
                      )}
                    </li>
                  );
                })}
              </ul>
            </div>
          );
        })}
      </div>
    </ObjectSectionCard>
  );
}

function BackupSettingsLink({ wsId, agent, identityId }: { wsId: string; agent: Agent; identityId: string }) {
  const { t } = useT("runtimes");
  const paths = useWorkspacePaths();
  const labelId = useId();
  const canEdit = useAgentPermissions(agent, wsId).canEdit.allowed;
  if (!canEdit || agent.archived_at) return null;

  return (
    <AppLink
      id={labelId}
      href={`${paths.agentDetail(agent.id)}?view=runtime_order`}
      aria-labelledby={`${labelId} ${identityId}`}
      className="inline-flex min-h-11 items-center underline"
    >
      {t(($) => $.machine.drain.backup_settings)}
    </AppLink>
  );
}

/**
 * Give the agent of a run its first backup machine and move the run there, in
 * one click.
 */
function MoveRun({
  wsId,
  runtimeId,
  taskId,
  agent,
  runtimes,
  nameOf,
  effectId,
  identityId,
}: {
  wsId: string;
  runtimeId: string;
  taskId: string;
  agent: Agent;
  runtimes: AgentRuntime[];
  nameOf: (runtimeId: string) => string;
  effectId: string;
  identityId: string;
}) {
  const { t } = useT("runtimes");
  const userId = useAuthStore((state) => state.user?.id ?? null);
  const canEdit = useAgentPermissions(agent, wsId).canEdit.allowed;
  const { data: order } = useQuery({ ...runtimeOrderOptions(wsId, agent.id), enabled: canEdit });
  const save = useSaveRuntimeOrder(agent.id);
  const drain = useDrainMachine(wsId);
  const buttonId = useId();
  const current = runtimes.find(({ id }) => id === agent.runtime_id);
  // While moves are off or held, a new backup would not take the run.
  const backup =
    canEdit && order?.enabled && !order.held && current
      ? backupCandidates(runtimes, current, userId).find(
          ({ id }) => !order.entries.some((entry) => entry.runtime_id === id),
        )
      : undefined;
  if (!order || !backup) return null;

  const name = nameOf(backup.id);
  const move = async () => {
    try {
      await save.mutateAsync([...startedRuntimeOrder(agent, order.entries), backupEntry(agent, backup.id)]);
      await drain.mutateAsync({ runtimeId, taskId });
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t(($) => $.machine.drain.move_failed));
    }
  };
  return (
    <Button
      id={buttonId}
      data-move-run=""
      size="sm"
      variant="outline"
      className="min-h-11 whitespace-normal"
      aria-labelledby={`${buttonId} ${identityId}`}
      aria-describedby={effectId}
      disabled={save.isPending || drain.isPending}
      onClick={() => void move()}
    >
      {t(($) => $.machine.drain.move, { name })}
    </Button>
  );
}

function RunName({ id, run, agentName }: { id: string; run: MachineRun; agentName?: string }) {
  const { t } = useT("runtimes");
  const paths = useWorkspacePaths();
  const prefix = useCurrentWorkspace()?.issue_prefix;
  const identifier = prefix && run.issue_number ? `${prefix}-${run.issue_number}` : null;
  return (
    <div id={id} className="min-w-0 break-words">
      <AppLink href={paths.agentDetail(run.agent_id)} className="block font-medium hover:underline">
        {agentName ?? t(($) => $.machine.drain.agent)}
      </AppLink>
      {run.issue_id ? (
        <AppLink
          href={paths.issueDetail(issueRouteRef({ id: run.issue_id, identifier }))}
          className="block text-muted-foreground hover:underline"
        >
          {[identifier, run.issue_title].filter(Boolean).join(" ")}
        </AppLink>
      ) : (
        <p className="text-muted-foreground">{t(($) => $.machine.drain.no_issue)}</p>
      )}
    </div>
  );
}
