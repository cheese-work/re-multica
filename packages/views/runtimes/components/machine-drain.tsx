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
import { cn } from "@multica/ui/lib/utils";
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
    switch (run.stays_reason) {
      case "":
        return [here, t(($) => $.machine.drain.backup, { name })];
      case "not_an_issue":
        return [here, t(($) => $.machine.drain.stays_not_an_issue)];
      case "no_backup":
        return [here, t(($) => $.machine.drain.stays_no_backup)];
      case "follow_up":
        return [here, t(($) => $.machine.drain.stays_follow_up)];
      case "no_access":
        return [here, t(($) => $.machine.drain.stays_no_access)];
      case "project_folder":
        return [here, t(($) => $.machine.drain.stays_project_folder)];
      default:
        return [here, t(($) => $.machine.drain.stays_cannot_steer)];
    }
  };

  return (
    <ObjectSectionCard className="@container">
      <ul aria-label={t(($) => daemon ? $.sandbox.daemon_runs : $.machine.drain.runs_label)} className="divide-y">
        {runs.map((run) => {
          const [status, detail] = statusOf(run);
          const agent = agents.find(({ id }) => id === run.agent_id);
          const text = detail && <p className="text-muted-foreground">{detail}</p>;
          return (
            <li
              key={run.task_id}
              className="grid gap-x-6 gap-y-1.5 px-3 py-2 text-caption @2xl:grid-cols-[minmax(0,1fr)_8rem_minmax(0,1fr)] @2xl:items-center"
            >
              <RunName run={run} agentName={agent?.name} />
              <Track state={run.state} movable={run.state !== "finished" && !run.stays_reason} />
              <div className="min-w-0">
                <p>{status}</p>
                {paused && agent && run.state === "running" && run.stays_reason === "no_backup" ? (
                  <MoveRun wsId={wsId} runtimeId={runtimeId} taskId={run.task_id} agent={agent} runtimes={runtimes} nameOf={nameOf}>
                    {text}
                  </MoveRun>
                ) : (
                  text
                )}
              </div>
            </li>
          );
        })}
      </ul>
    </ObjectSectionCard>
  );
}

/**
 * Give the agent of a run its first backup machine and move the run there, in
 * one click. Shows `children` while there is no machine to offer.
 */
function MoveRun({
  wsId,
  runtimeId,
  taskId,
  agent,
  runtimes,
  nameOf,
  children,
}: {
  wsId: string;
  runtimeId: string;
  taskId: string;
  agent: Agent;
  runtimes: AgentRuntime[];
  nameOf: (runtimeId: string) => string;
  children: React.ReactNode;
}) {
  const { t } = useT("runtimes");
  const userId = useAuthStore((state) => state.user?.id ?? null);
  const canEdit = useAgentPermissions(agent, wsId).canEdit.allowed;
  const { data: order } = useQuery({ ...runtimeOrderOptions(wsId, agent.id), enabled: canEdit });
  const save = useSaveRuntimeOrder(agent.id);
  const drain = useDrainMachine(wsId);
  const effectId = useId();
  const current = runtimes.find(({ id }) => id === agent.runtime_id);
  // While moves are off or held, a new backup would not take the run.
  const backup =
    canEdit && order?.enabled && !order.held && current
      ? backupCandidates(runtimes, current, userId).find(
          ({ id }) => !order.entries.some((entry) => entry.runtime_id === id),
        )
      : undefined;
  if (!order || !backup) return children;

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
    <>
      <p id={effectId} className="text-muted-foreground">{t(($) => $.machine.drain.move_effect, { name })}</p>
      <Button
        size="sm"
        variant="outline"
        className="mt-1.5"
        aria-describedby={effectId}
        disabled={save.isPending || drain.isPending}
        onClick={() => void move()}
      >
        {t(($) => $.machine.drain.move, { name })}
      </Button>
    </>
  );
}

function RunName({ run, agentName }: { run: MachineRun; agentName?: string }) {
  const { t } = useT("runtimes");
  const paths = useWorkspacePaths();
  const prefix = useCurrentWorkspace()?.issue_prefix;
  const identifier = prefix && run.issue_number ? `${prefix}-${run.issue_number}` : null;
  return (
    <div className="min-w-0">
      <AppLink href={paths.agentDetail(run.agent_id)} className="block truncate font-medium hover:underline">
        {agentName ?? t(($) => $.machine.drain.agent)}
      </AppLink>
      {run.issue_id ? (
        <AppLink
          href={paths.issueDetail(issueRouteRef({ id: run.issue_id, identifier }))}
          className="block truncate text-muted-foreground hover:underline"
        >
          {[identifier, run.issue_title].filter(Boolean).join(" ")}
        </AppLink>
      ) : (
        <p className="truncate text-muted-foreground">{t(($) => $.machine.drain.no_issue)}</p>
      )}
    </div>
  );
}

/** From this machine (left) to its backup (right). The status says the same in words. */
function Track({ state, movable }: { state: string; movable: boolean }) {
  const at = state === "moved" ? "100%" : state === "moving" ? "60%" : "0%";
  const color = movable ? "bg-brand" : "bg-muted-foreground";
  return (
    <div aria-hidden="true" className="relative mx-1 h-2">
      <div className="absolute inset-x-0 top-1/2 h-0.5 -translate-y-1/2 rounded-full bg-border" />
      <div className={cn("absolute left-0 top-1/2 h-0.5 -translate-y-1/2 rounded-full", color)} style={{ width: at }} />
      <div className={cn("absolute top-0 size-2 -translate-x-1/2 rounded-full", color)} style={{ left: at }} />
    </div>
  );
}
