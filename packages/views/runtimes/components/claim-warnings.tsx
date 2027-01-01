"use client";

import { useCallback } from "react";
import { useQuery } from "@tanstack/react-query";
import { agentTaskSnapshotOptions } from "@multica/core/agents/queries";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import type { RuntimeQueueWait } from "@multica/core/runtimes";
import { useCurrentWorkspace } from "@multica/core/paths";
import type { AgentRuntime, AgentTask } from "@multica/core/types";
import { useLocale, useT } from "../../i18n";
import { claimWorkload, claimsStatus, queuedClaimReason } from "./claim-status";
import { runtimeMachineId, runtimeRowLabel, type RuntimeMachine } from "./runtime-machines";
import { useDaemonLabel } from "./sandbox-reading";

export function useClaimText() {
  return useT("runtimes").t;
}

export function useMachineQueueWaitText() {
  const t = useClaimText();
  const locale = useLocale();
  return useCallback((wait: RuntimeQueueWait) => {
    const date = (value?: string) => {
      const at = Date.parse(value ?? "");
      return Number.isFinite(at)
        ? new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short" }).format(at)
        : undefined;
    };
    const since = date(wait.since);
    const lastClaim = date(wait.last_claim);
    const reason = wait.reason === "old_daemon" ? "unknown" : wait.reason;
    return [
      wait.machine,
      t(($) => $.claim_pause.reason[reason]),
      since && t(($) => $.claim_pause.since, { since }),
      lastClaim
        ? t(($) => $.claim_pause.last_claim, { when: lastClaim })
        : t(($) => $.claim_pause.no_last_claim),
      t(($) => $.queued, { count: wait.waiting }),
      wait.reason === "old_daemon"
        ? t(($) => $.claim_pause.update_daemon, { version: wait.version ?? "" })
        : t(($) => $.claim_pause.resume[reason]),
    ].filter(Boolean).join(" · ");
  }, [locale, t]);
}

export function useRunMachineQueueWait(task: AgentTask) {
  const wsId = useCurrentWorkspace()?.id ?? "";
  const format = useMachineQueueWaitText();
  const { data: runtimes } = useQuery({
    ...runtimeListOptions(wsId),
    enabled: Boolean(wsId && task.runtime_id && task.status === "queued" && !task.restricted),
  });
  if (task.status !== "queued" || task.provider_wait_reason || task.restricted) return undefined;
  const wait = runtimes?.find((runtime) => runtime.id === task.runtime_id)?.machine_queue_wait;
  return wait ? format(wait) : undefined;
}

export function MachineClaimWarnings({ machine, workload }: {
  machine: RuntimeMachine;
  workload: ReturnType<typeof claimWorkload>;
}) {
  const t = useClaimText();
  const locale = useLocale();
  const daemonLabel = useDaemonLabel();
  const formatWait = useMachineQueueWaitText();
  const waits = new Set<string>();
  const daemons = new Set(machine.runtimes.map(runtimeMachineId));
  const groups = new Map<string, { runtime: AgentRuntime; status: NonNullable<ReturnType<typeof claimsStatus>>; queued: number; size: number }>();
  for (const runtime of machine.runtimes) {
    if (runtime.machine_queue_wait) {
      waits.add(formatWait(runtime.machine_queue_wait));
      continue;
    }
    const status = claimsStatus(runtime, workload.active.get(runtime.id));
    if (!status) continue;
    const key = runtimeMachineId(runtime) + ":" + status.reason;
    const queued = workload.queued.get(runtime.id) ?? 0;
    const group = groups.get(key);
    if (group) {
      group.queued += queued;
      group.size++;
      if (status.since && (!group.status.since || Date.parse(status.since) < Date.parse(group.status.since))) {
        group.status = status;
      }
    } else {
      groups.set(key, { runtime, status, queued, size: 1 });
    }
  }
  if (!groups.size && !waits.size) return null;
  return (
    <div className="space-y-1 whitespace-normal wrap-anywhere text-caption">
      {Array.from(waits, (wait) => <p key={wait} className="text-warning">{wait}</p>)}
      {Array.from(groups, ([key, { runtime, status, queued, size }]) => {
        const at = Date.parse(status.since ?? "");
        const since = Number.isFinite(at)
          ? new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short" }).format(at)
          : null;
        const reason = t(($) => $.claim_pause.reason[status.reason]);
        const daemon = daemonLabel(runtime, machine.title);
        const name = daemons.size > 1 && runtime.daemon_id ? `${daemon} (${runtime.daemon_id.slice(-8)})`
          : size < machine.runtimes.length ? runtimeRowLabel(runtime, machine.title) : null;
        return (
          <div key={key}>
            <p className={status.reason === "unknown" ? "text-muted-foreground" : "text-warning"}>
              {`${name ?? machine.title} · ${reason}`}
            </p>
            <p className="text-muted-foreground">
              {since ? t(($) => $.claim_pause.since, { since })
                : status.reason !== "unknown" && t(($) => $.claim_pause.since_unknown)}
              {since || status.reason !== "unknown" ? " · " : ""}
              {t(($) => $.queued, { count: queued })}
              {" · "}{t(($) => $.claim_pause.resume[status.reason])}
            </p>
          </div>
        );
      })}
    </div>
  );
}

export function AgentClaimWarning({ agentId, runtimes }: { agentId: string; runtimes: AgentRuntime[] }) {
  const wsId = useCurrentWorkspace()?.id ?? "";
  const t = useClaimText();
  const formatWait = useMachineQueueWaitText();
  const { data: tasks } = useQuery({ ...agentTaskSnapshotOptions(wsId), enabled: false });
  if (!tasks?.some((task) => task.agent_id === agentId && task.status === "queued")) return null;
  const { active, queued } = claimWorkload(tasks);
  const reasons = new Set(tasks.filter((task) => task.agent_id === agentId).flatMap((task) => {
    if (task.status !== "queued" || task.restricted) return [];
    const runtime = runtimes.find((runtime) => runtime.id === task.runtime_id);
    if (!task.provider_wait_reason && runtime?.machine_queue_wait) return [formatWait(runtime.machine_queue_wait)];
    const reason = queuedClaimReason(task, runtime, active.get(task.runtime_id));
    if (reason === "unknown" && runtime) {
      return [formatWait({ machine: runtime.custom_name || runtime.name, reason, waiting: queued.get(runtime.id) ?? 0 })];
    }
    return reason ? [t(($) => $.claim_pause.reason[reason])] : [];
  }));
  return reasons.size > 0 ? (
    <p className="text-caption text-warning">
      {[...reasons].map((line) => <span className="block" key={line}>{line}</span>)}
    </p>
  ) : null;
}
