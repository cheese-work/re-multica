"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import type { MachineRun } from "@multica/core/api/schemas";
import { issueRouteRef, useCurrentWorkspace, useWorkspacePaths } from "@multica/core/paths";
import { useDrainMachine } from "@multica/core/runtimes/mutations";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import { agentListOptions } from "@multica/core/workspace/queries";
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
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";
import { ObjectSectionCard } from "../../layout/object-page";
import { AppLink } from "../../navigation";
import { buildRuntimeMachines } from "./runtime-machines";

/** A drain would still ask this run to move. */
export const canMove = (run: MachineRun) => run.state === "running" && !run.stays_reason;

/** Pause the machine and hand its runs to backup machines, after a confirmation. */
export function DrainMachineButton({
  wsId,
  runtimeId,
  machineName,
  disabled,
}: {
  wsId: string;
  runtimeId: string;
  machineName: string;
  disabled: boolean;
}) {
  const { t } = useT("runtimes");
  const drain = useDrainMachine(wsId);
  const [confirming, setConfirming] = useState(false);
  return (
    <>
      <Button size="sm" disabled={disabled || drain.isPending} onClick={() => setConfirming(true)}>
        {t(($) => $.machine.drain.drain)}
      </Button>
      <AlertDialog open={confirming} onOpenChange={(open) => !drain.isPending && setConfirming(open)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t(($) => $.machine.drain.confirm_title, { name: machineName })}</AlertDialogTitle>
            <AlertDialogDescription>{t(($) => $.machine.drain.confirm_effect)}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={drain.isPending}>
              {t(($) => $.machine.rename_dialog.cancel)}
            </AlertDialogCancel>
            <Button
              disabled={drain.isPending}
              onClick={() =>
                void drain.mutateAsync(runtimeId).then(
                  () => setConfirming(false),
                  () => toast.error(t(($) => $.machine.drain.failed)),
                )
              }
            >
              {t(($) => $.machine.drain.drain)}
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}

/** Each run on the machine, where it would go, and how far it is. */
export function MachineRuns({ wsId, runs, paused }: { wsId: string; runs: MachineRun[]; paused: boolean }) {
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
      default:
        return [here, t(($) => $.machine.drain.stays_cannot_steer)];
    }
  };

  return (
    <ObjectSectionCard className="@container">
      <ul aria-label={t(($) => $.machine.drain.runs_label)} className="divide-y">
        {runs.map((run) => {
          const [status, detail] = statusOf(run);
          return (
            <li
              key={run.task_id}
              className="grid gap-x-6 gap-y-1.5 px-3 py-2.5 text-caption @2xl:grid-cols-[minmax(0,1fr)_8rem_minmax(0,1fr)] @2xl:items-center"
            >
              <RunName run={run} agentName={agents.find(({ id }) => id === run.agent_id)?.name} />
              <Track state={run.state} movable={run.state !== "finished" && !run.stays_reason} />
              <div className="min-w-0">
                <p>{status}</p>
                {detail && <p className="text-muted-foreground">{detail}</p>}
              </div>
            </li>
          );
        })}
      </ul>
    </ObjectSectionCard>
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
