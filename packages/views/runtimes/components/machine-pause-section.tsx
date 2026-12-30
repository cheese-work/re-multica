"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { useUpdateRuntime } from "@multica/core/runtimes/mutations";
import { machineRunsOptions } from "@multica/core/runtimes/queries";
import type { AgentRuntime } from "@multica/core/types";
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
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { HelpPopover } from "../../common/help-popover";
import { useT } from "../../i18n";
import { ObjectSection, ObjectSectionCard } from "../../layout/object-page";
import { canMove, DrainMachineButton, MachineRuns } from "./machine-drain";
import { MachineShutdownState } from "./machine-shutdown-state";

const REASON_MAX = 200;

/**
 * Pause or resume a whole machine. The server changes every runtime on the
 * machine the viewer may edit, so the state shown counts all of them: a member
 * who shares a machine can end up with only their own runtimes paused.
 */
export function MachinePauseSection({
  wsId,
  machineName,
  runtimes,
  editableRuntimeId,
  daemon = false,
}: {
  wsId: string;
  machineName: string;
  runtimes: AgentRuntime[];
  /** A runtime the viewer may edit, or null when they may edit none. */
  editableRuntimeId: string | null;
  daemon?: boolean;
}) {
  const { t } = useT("runtimes");
  const update = useUpdateRuntime(wsId);
  const [confirming, setConfirming] = useState(false);
  const [reason, setReason] = useState("");
  const paused = runtimes.filter((runtime) => runtime.paused_at);
  const offline = daemon && !runtimes.some((runtime) => runtime.status === "online");
  const note = paused.find((runtime) => runtime.pause_reason)?.pause_reason;

  const machineRuntime = runtimes.find(
    (runtime) =>
      runtime.id === editableRuntimeId && runtime.runtime_mode === "local" && runtime.daemon_id,
  );

  const { data: runs, isError: runsFailed } = useQuery({
    ...machineRunsOptions(wsId, machineRuntime?.id ?? ""),
    enabled: !!machineRuntime,
  });
  const moved = runs?.filter((run) => run.state === "moved").length ?? 0;
  const handedOver = runs?.some((run) => run.state === "moved" || run.state === "moving");

  const apply = (next: boolean) => {
    if (!editableRuntimeId || (next && offline)) return;
    const trimmed = reason.trim();
    void update
      .mutateAsync({
        runtimeId: editableRuntimeId,
        patch: {
          paused: next,
          apply_to_machine: true,
          ...(next && trimmed ? { pause_reason: trimmed } : {}),
        },
      })
      .then(
        () => setConfirming(false),
        (err: unknown) =>
          toast.error(
            err instanceof Error && err.message ? err.message : t(($) => $.machine.pause.failed),
          ),
      );
  };

  const state =
    offline ? t(($) => $.health.offline.label)
      : paused.length === 0 ? t(($) => daemon ? $.sandbox.daemon_taking_runs : $.machine.pause.state_active)
      : paused.length === runtimes.length ? t(($) => daemon ? $.machine.pause.badge : $.machine.pause.state_paused)
      : t(($) => $.machine.pause.state_partial, { paused: paused.length, total: runtimes.length });

  return (
    <ObjectSection
      title={
        <span className="flex items-center gap-1">
          {t(($) => $.machine.pause.title)}
          <HelpPopover label={t(($) => $.machine.pause.help_label)}>
            {daemon ? <p>{t(($) => $.sandbox.daemon_pause_effect)}</p> : (
              <>
                <p>{t(($) => $.machine.pause.help_what)}</p>
                <p>{t(($) => $.machine.pause.help_when)}</p>
              </>
            )}
            <p>{t(($) => $.machine.pause.help_running)}</p>
            <p>{t(($) => daemon ? $.sandbox.daemon_drain_effect : $.machine.drain.help)}</p>
          </HelpPopover>
        </span>
      }
    >
      <ObjectSectionCard className="flex flex-wrap items-center gap-2 divide-y-0 px-3 py-2 text-caption">
        <div className="min-w-0 flex-1 basis-48">
          <p>{state}</p>
          {offline && <p className="text-muted-foreground">{t(($) => $.sandbox.offline_recovery)}</p>}
          {note && <p className="break-words text-muted-foreground">{note}</p>}
          {machineRuntime && !daemon && (
            <MachineShutdownState wsId={wsId} runtimeId={machineRuntime.id} paused={paused.length > 0} />
          )}
          {runs && handedOver && (
            <p className="text-muted-foreground">
              {t(($) => $.machine.drain.progress, { moved, total: runs.length })}
            </p>
          )}
          {machineRuntime && (runsFailed || runs === null) && (
            <p className="text-muted-foreground">{t(($) => daemon ? $.sandbox.daemon_runs_failed : $.machine.drain.runs_failed)}</p>
          )}
          {!editableRuntimeId && (
            <p className="text-muted-foreground">{t(($) => $.machine.pause.no_permission)}</p>
          )}
        </div>
        {paused.length > 0 && (
          <Button size="sm" disabled={!editableRuntimeId || update.isPending} onClick={() => apply(false)}>
            {t(($) => $.machine.pause.resume)}
          </Button>
        )}
        {paused.length < runtimes.length && (
          <Button
            size="sm"
            variant="outline"
            disabled={offline || !editableRuntimeId || update.isPending}
            onClick={() => {
              setReason("");
              setConfirming(true);
            }}
          >
            {t(($) => $.machine.pause.pause)}
          </Button>
        )}
        {machineRuntime && runs && (paused.length < runtimes.length || runs.some(canMove)) && (
          <DrainMachineButton
            wsId={wsId}
            runtimeId={machineRuntime.id}
            disabled={update.isPending}
            daemon={daemon}
          />
        )}
      </ObjectSectionCard>
      {machineRuntime && !!runs?.length && (
        <MachineRuns wsId={wsId} runtimeId={machineRuntime.id} runs={runs} paused={paused.length > 0} daemon={daemon} />
      )}

      <AlertDialog open={confirming} onOpenChange={(open) => !update.isPending && setConfirming(open)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t(($) => daemon ? $.sandbox.pause_daemon : $.machine.pause.confirm_title, { name: machineName })}</AlertDialogTitle>
            <AlertDialogDescription>{t(($) => $.machine.pause.confirm_effect)}</AlertDialogDescription>
          </AlertDialogHeader>
          <div className="space-y-1.5">
            <Label htmlFor="machine-pause-reason">{t(($) => $.machine.pause.reason_label)}</Label>
            <Input
              id="machine-pause-reason"
              value={reason}
              maxLength={REASON_MAX}
              onChange={(event) => setReason(event.target.value)}
            />
          </div>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={update.isPending}>
              {t(($) => $.machine.rename_dialog.cancel)}
            </AlertDialogCancel>
            <Button disabled={offline || update.isPending} onClick={() => apply(true)}>
              {t(($) => $.machine.pause.pause)}
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </ObjectSection>
  );
}
