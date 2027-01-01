"use client";

import { useQuery } from "@tanstack/react-query";
import { agentTaskSnapshotOptions } from "@multica/core/agents/queries";
import { useWorkspaceId } from "@multica/core/hooks";
import type { AgentRuntime, AgentTask } from "@multica/core/types";
import { useLocale, useT } from "../../i18n";
import { claimWorkload, claimsStatus, queuedClaimReason } from "./claim-status";
import { runtimeMachineId, runtimeRowLabel, type RuntimeMachine } from "./runtime-machines";
import { useDaemonLabel } from "./sandbox-reading";

export function useClaimText() {
  return useT("runtimes").t;
}

export function MachineClaimWarnings({ machine, workload }: {
  machine: RuntimeMachine;
  workload: ReturnType<typeof claimWorkload>;
}) {
  const t = useClaimText();
  const locale = useLocale();
  const daemonLabel = useDaemonLabel();
  const daemons = new Set(machine.runtimes.map(runtimeMachineId));
  const groups = new Map<string, { runtime: AgentRuntime; status: NonNullable<ReturnType<typeof claimsStatus>>; queued: number; size: number }>();
  for (const runtime of machine.runtimes) {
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
  if (!groups.size) return null;
  return (
    <div className="space-y-1 whitespace-normal wrap-anywhere text-caption">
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
              {name ? `${name} · ${reason}` : reason}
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

export function useQueueWaitText() {
  const t = useClaimText();
  const locale = useLocale();
  return (wait: NonNullable<AgentTask["queue_wait"]>) => {
    const reason = wait.reason === "review_evidence_timeout" || wait.reason === "review_evidence_unavailable" ||
      wait.reason === "claim_input_unavailable" || wait.reason === "review_checks" ? wait.reason : "claim_failed";
    const parts = [t(($) => $.claim_pause.task_wait[reason])];
    if (wait.attempts) parts.push(t(($) => $.claim_pause.task_wait.attempts, { count: wait.attempts }));
    const next = Date.parse(wait.next_try_at ?? "");
    if (Number.isFinite(next)) {
      const at = new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short" }).format(next);
      parts.push(t(($) => $.claim_pause.task_wait.next_try, { at }));
    }
    return parts.join(" · ");
  };
}

export function AgentClaimWarning({ agentId, runtimes }: { agentId: string; runtimes: AgentRuntime[] }) {
  const wsId = useWorkspaceId();
  const t = useClaimText();
  const queueWaitText = useQueueWaitText();
  const { data: tasks } = useQuery({ ...agentTaskSnapshotOptions(wsId), enabled: false });
  if (!tasks?.some((task) => task.agent_id === agentId && task.status === "queued")) return null;
  const { active } = claimWorkload(tasks);
  const reasons = new Set(tasks.filter((task) => task.agent_id === agentId && task.status === "queued" && !task.restricted).map((task) => {
    if (task.queue_wait) return queueWaitText(task.queue_wait);
    const reason = queuedClaimReason(task, runtimes.find((runtime) => runtime.id === task.runtime_id), active.get(task.runtime_id));
    return t(($) => $.claim_pause.reason[reason ?? "unknown"]);
  }));
  return reasons.size > 0 ? (
    <p className="text-caption text-warning">
      {t(($) => $.claim_pause.waiting, { reason: [...reasons].join(" · ") })}
    </p>
  ) : null;
}
