"use client";

import { useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { agentTaskSnapshotOptions } from "@multica/core/agents/queries";
import { useWorkspaceId } from "@multica/core/hooks";
import { useCurrentWorkspace, useWorkspacePaths } from "@multica/core/paths";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import { useDispatchPause } from "@multica/core/workspace/dispatch-pause";
import { agentListOptions } from "@multica/core/workspace/queries";
import { AlertTriangle } from "@multica/ui/icons";
import { useT } from "../i18n";
import { AppLink } from "../navigation";
import { waitingMachine } from "../runtimes/components/claim-status";
import { runtimeDeviceName, runtimeMachineId } from "../runtimes/components/runtime-machines";

export function RuntimeClaimBanner() {
  const wsId = useWorkspaceId();
  const paths = useWorkspacePaths();
  const workspace = useCurrentWorkspace();
  const paused = useDispatchPause(workspace?.settings);
  const { t } = useT("runtimes");
  const { data: tasks } = useQuery({ ...agentTaskSnapshotOptions(wsId), enabled: false });
  const { data: agents } = useQuery({ ...agentListOptions(wsId), enabled: false });
  // Heartbeats don't emit runtime-list events. The shared cache also feeds
  // issue run summaries. Poll when queued work could make a banner relevant.
  const queued = tasks?.some((task) => task.status === "queued") ?? false;
  const { data: runtimes } = useQuery({
    ...runtimeListOptions(wsId),
    enabled: queued && !paused,
    refetchInterval: 30_000,
  });
  const waiting = useMemo(() => {
    if (paused || !queued || !runtimes || !agents || !tasks) return null;
    return waitingMachine(runtimes, agents, tasks);
  }, [paused, queued, runtimes, agents, tasks]);
  if (!waiting) return null;
  const name = waiting.runtime.custom_name || runtimeDeviceName(waiting.runtime) || waiting.runtime.name;
  const reason = t(($) => $.claim_pause.reason[waiting.reason]);
  return (
    <section role="status" className="mx-3 my-2 flex shrink-0 items-start gap-2 rounded-lg bg-warning/10 px-3 py-2 text-caption">
      <AlertTriangle aria-hidden="true" className="size-4 shrink-0 text-warning" />
      <AppLink className="min-w-0 wrap-anywhere underline" href={paths.runtimeDetail(runtimeMachineId(waiting.runtime))}>
        {t(($) => $.claim_pause.banner, { name, reason })}
      </AppLink>
    </section>
  );
}
