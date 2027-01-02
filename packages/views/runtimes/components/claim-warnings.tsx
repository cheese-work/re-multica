"use client";

import { useCallback } from "react";
import { useQuery } from "@tanstack/react-query";
import { deriveAgentPresenceDetail } from "@multica/core/agents/derive-presence";
import { agentTaskSnapshotOptions } from "@multica/core/agents/queries";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import type { RuntimeQueueWait } from "@multica/core/runtimes";
import { useCurrentWorkspace } from "@multica/core/paths";
import type { Agent, AgentRuntime, AgentTask } from "@multica/core/types";
import { agentListOptions } from "@multica/core/workspace/queries";
import { deriveQueuedWaitKind } from "../../issues/components/queued-agent-switch";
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
      lastClaim && t(($) => $.claim_pause.last_claim, { when: lastClaim }),
      t(($) => $.queued, { count: wait.waiting }),
      wait.reason === "old_daemon"
        ? t(($) => $.claim_pause.update_daemon, { version: wait.version ?? "" })
        : t(($) => $.claim_pause.resume[reason]),
    ].filter(Boolean).join(" · ");
  }, [locale, t]);
}

function useQueuedRuntimeList(wsId: string, hasQueuedRuns: boolean) {
  return useQuery({
    ...runtimeListOptions(wsId),
    enabled: Boolean(wsId && hasQueuedRuns),
    // The workspace runtime cache is not refreshed by task events.
    refetchInterval: hasQueuedRuns ? 15_000 : false,
  }).data;
}

function queuedRunReason(
  task: AgentTask,
  runtime: AgentRuntime | undefined,
  active: number | undefined,
  agent: Agent | undefined,
  tasks: readonly AgentTask[] | undefined,
) {
  const reason = queuedClaimReason(task, runtime, active);
  if (reason && reason !== "unknown") return reason;
  const presence = agent && tasks ? deriveAgentPresenceDetail({
    agent,
    runtime: runtime ?? null,
    tasks: tasks.filter((entry) => entry.agent_id === agent.id),
    now: Date.now(),
  }) : null;
  const kind = deriveQueuedWaitKind({ task, presence, issueTasks: task.issue_id ? tasks : undefined });
  if (kind === "agent_busy" || kind === "busy_same_issue") return "agent_busy";
  return undefined;
}

export function useRunMachineQueueWait(task: AgentTask) {
  const wsId = useCurrentWorkspace()?.id ?? "";
  const format = useMachineQueueWaitText();
  const enabled = task.status === "queued" && Boolean(task.runtime_id) && !task.restricted;
  const runtimes = useQueuedRuntimeList(wsId, enabled);
  const wait = runtimes?.find((runtime) => runtime.id === task.runtime_id)?.machine_queue_wait;
  return enabled && wait ? { reason: wait.reason, text: format(wait) } : undefined;
}

export function useQueuedRunExplanation(task: AgentTask, agent?: Agent) {
  const wsId = useCurrentWorkspace()?.id ?? "";
  const t = useClaimText();
  const format = useMachineQueueWaitText();
  const queueWaitText = useQueueWaitText();
  const enabled = task.status === "queued" && !task.restricted;
  const runtimes = useQueuedRuntimeList(wsId, enabled && Boolean(task.runtime_id));
  const { data: tasks } = useQuery({ ...agentTaskSnapshotOptions(wsId), enabled: false });
  const { data: agents } = useQuery({ ...agentListOptions(wsId), enabled: false });
  if (!enabled) return undefined;
  if (task.queue_wait) return queueWaitText(task.queue_wait);
  const runtime = runtimes?.find((entry) => entry.id === task.runtime_id);
  const reason = queuedRunReason(task, runtime, claimWorkload(tasks ?? []).active.get(task.runtime_id),
    agent ?? agents?.find((entry) => entry.id === task.agent_id), tasks);
  const wait = runtime?.machine_queue_wait;
  if (wait && (!reason || wait.reason === reason)) return format(wait);
  if (reason) {
    const label = t(($) => $.claim_pause.reason[reason]);
    return t(($) => $.claim_pause.waiting, { reason: task.provider_wait_reason ? `${label} · ${task.provider_wait_reason}` : label });
  }
  return undefined;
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
    const status = claimsStatus(runtime, workload.active.get(runtime.id));
    const wait = runtime.machine_queue_wait;
    if (wait && (!status || status.reason === "unknown" || status.reason === wait.reason)) {
      waits.add(formatWait(wait));
      continue;
    }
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
  return useCallback((wait: NonNullable<AgentTask["queue_wait"]>) => {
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
  }, [t, locale]);
}

export function AgentClaimWarning({ agentId, runtimes }: { agentId: string; runtimes: AgentRuntime[] }) {
  const wsId = useCurrentWorkspace()?.id ?? "";
  const t = useClaimText();
  const formatWait = useMachineQueueWaitText();
  const queueWaitText = useQueueWaitText();
  const { data: tasks } = useQuery({ ...agentTaskSnapshotOptions(wsId), enabled: false });
  const { data: agents } = useQuery({ ...agentListOptions(wsId), enabled: false });
  const queued = tasks?.filter((task) => task.agent_id === agentId && task.status === "queued" && !task.restricted) ?? [];
  const currentRuntimes = useQueuedRuntimeList(wsId, queued.length > 0) ?? runtimes;
  const { active } = claimWorkload(tasks ?? []);
  const agent = agents?.find((entry) => entry.id === agentId);
  const reasons = new Set(queued.flatMap((task) => {
    if (task.queue_wait) return [t(($) => $.claim_pause.waiting, { reason: queueWaitText(task.queue_wait) })];
    const runtime = currentRuntimes.find((entry) => entry.id === task.runtime_id);
    const reason = queuedRunReason(task, runtime, active.get(task.runtime_id), agent, tasks);
    const wait = runtime?.machine_queue_wait;
    if (wait && (!reason || wait.reason === reason)) return [formatWait(wait)];
    return [t(($) => $.claim_pause.waiting, { reason: t(($) => $.claim_pause.reason[reason ?? "unknown"]) })];
  }));
  return reasons.size > 0 ? (
    <p className="text-caption text-warning">
      {[...reasons].map((line) => <span className="block" key={line}>{line}</span>)}
    </p>
  ) : null;
}
