"use client";

import { useCallback, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { agentTaskSnapshotOptions } from "@multica/core/agents/queries";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import type { RuntimeQueueWait } from "@multica/core/runtimes";
import { useCurrentWorkspace } from "@multica/core/paths";
import type { Agent, AgentRuntime, AgentTask } from "@multica/core/types";
import { agentListOptions } from "@multica/core/workspace/queries";
import { ChevronDown } from "@multica/ui/icons";
import {
  Popover,
  PopoverContent,
  PopoverDescription,
  PopoverTitle,
  PopoverTrigger,
} from "@multica/ui/components/ui/popover";
import { useLocale, useT } from "../../i18n";
import { agentLoad, claimWorkload, claimsStatus, queuedClaimReason } from "./claim-status";
import { runtimeMachineId, runtimeRowLabel, type RuntimeMachine } from "./runtime-machines";
import { useDaemonLabel } from "./sandbox-reading";

export function useClaimText() {
  return useT("runtimes").t;
}

// What a wait notice says after its reason, one fact per entry.
function useWaitFacts() {
  const t = useClaimText();
  const locale = useLocale();
  return useCallback((wait: Omit<RuntimeQueueWait, "machine">) => {
    const date = (value?: string) => {
      const at = Date.parse(value ?? "");
      return Number.isFinite(at)
        ? new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short" }).format(at)
        : undefined;
    };
    const since = date(wait.since);
    const lastClaim = date(wait.last_claim);
    return [
      since && t(($) => $.claim_pause.since, { since }),
      lastClaim && t(($) => $.claim_pause.last_claim, { when: lastClaim }),
      wait.waiting > 0 && t(($) => $.queued, { count: wait.waiting }),
      wait.reason === "old_daemon"
        ? t(($) => $.claim_pause.update_daemon, { version: wait.version ?? "" })
        : t(($) => $.claim_pause.resume[wait.reason as Exclude<typeof wait.reason, "old_daemon">]),
    ].filter((fact): fact is string => Boolean(fact));
  }, [locale, t]);
}

export function useMachineQueueWaitText() {
  const t = useClaimText();
  const facts = useWaitFacts();
  return useCallback((wait: RuntimeQueueWait) => {
    const reason = wait.reason === "old_daemon" ? "unknown" : wait.reason;
    return [wait.machine, t(($) => $.claim_pause.reason[reason]), ...facts(wait)].join(" · ");
  }, [facts, t]);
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
  runtimes: readonly AgentRuntime[] | undefined,
) {
  const reason = queuedClaimReason(task, runtime, active);
  if (reason && reason !== "unknown") return reason;
  const load = agentLoad(task, agent, tasks, runtimes);
  return load.full || load.sameIssue ? "agent_busy" as const : undefined;
}

export function useRunMachineQueueWait(task: AgentTask) {
  const wsId = useCurrentWorkspace()?.id ?? "";
  const format = useMachineQueueWaitText();
  const enabled = task.status === "queued" && Boolean(task.runtime_id) && !task.restricted;
  const runtimes = useQueuedRuntimeList(wsId, enabled);
  const wait = runtimes?.find((runtime) => runtime.id === task.runtime_id)?.machine_queue_wait;
  return enabled && wait ? { reason: wait.reason, text: format(wait) } : undefined;
}

function useQueuedRunFacts(task: AgentTask, knownAgent?: Agent) {
  const wsId = useCurrentWorkspace()?.id ?? "";
  const enabled = task.status === "queued" && !task.restricted;
  const runtimes = useQueuedRuntimeList(wsId, enabled && Boolean(task.runtime_id));
  const { data: tasks } = useQuery({ ...agentTaskSnapshotOptions(wsId), enabled: false });
  const { data: agents } = useQuery({ ...agentListOptions(wsId), enabled: false });
  if (!enabled) return undefined;
  const agent = knownAgent ?? agents?.find((entry) => entry.id === task.agent_id);
  const runtime = runtimes?.find((entry) => entry.id === task.runtime_id);
  const { active, queued } = claimWorkload(tasks ?? []);
  const reason = queuedRunReason(task, runtime, active.get(task.runtime_id), agent, tasks, runtimes);
  return {
    runtime,
    reason,
    status: runtime && claimsStatus(runtime, active.get(task.runtime_id)),
    wait: runtime?.machine_queue_wait,
    waiting: queued.get(task.runtime_id) ?? 0,
    load: agentLoad(task, agent, tasks, runtimes),
  };
}

export function useQueuedRunExplanation(task: AgentTask, agent?: Agent) {
  const t = useClaimText();
  const format = useMachineQueueWaitText();
  const queueWaitText = useQueueWaitText();
  const facts = useQueuedRunFacts(task, agent);
  if (!facts) return undefined;
  if (task.queue_wait) return queueWaitText(task.queue_wait);
  const { reason, wait } = facts;
  if (wait && (!reason || wait.reason === reason)) return format(wait);
  if (reason) {
    const label = t(($) => $.claim_pause.reason[reason]);
    return t(($) => $.claim_pause.waiting, { reason: task.provider_wait_reason ? `${label} · ${task.provider_wait_reason}` : label });
  }
  return undefined;
}

/** One short reason for a run row, and the detail that opens from it. */
function useQueuedRunReason(task: AgentTask): { short: string; detail: string[] } | undefined {
  const t = useClaimText();
  const waitFacts = useWaitFacts();
  const queueWaitFacts = useQueueWaitFacts();
  const daemonLabel = useDaemonLabel();
  const facts = useQueuedRunFacts(task);
  if (!facts) return undefined;
  if (task.queue_wait) {
    const short = shortQueueWait(task.queue_wait.reason);
    return { short: t(($) => $.claim_pause.run[short]), detail: queueWaitFacts(task.queue_wait) };
  }
  const { runtime, status, wait, load } = facts;
  const reason = facts.reason ?? wait?.reason;
  if (!reason) return undefined;
  const short = reason === "agent_busy" && load.full && load.exact
    ? t(($) => $.claim_pause.run.agent_limit, { active: load.active, max: load.max })
    : t(($) => $.claim_pause.run[reason === "old_daemon" ? "unknown" : reason]);
  const machine = wait?.machine ?? (runtime && daemonLabel(runtime));
  const since = wait?.reason === reason ? wait.since : status?.reason === reason ? status.since : undefined;
  return {
    short,
    detail: [
      ...(task.provider_wait_reason ? [task.provider_wait_reason] : []),
      ...(machine ? [machine] : []),
      ...waitFacts({ ...wait, reason, since, waiting: wait?.waiting ?? facts.waiting }),
    ],
  };
}

function shortQueueWait(reason: string) {
  switch (reason) {
    case "review_checks":
    case "review_conflict": return reason;
    case "review_evidence_timeout":
    case "review_evidence_unavailable": return "review_evidence";
    case "review_no_runtime":
    case "review_author_unknown": return "review_no_runtime";
    default: return "retry";
  }
}

// The full notice is too long for a run row at any width. The row shows the
// short reason on one line; click, Enter, Space or tap opens the rest. With no
// known reason it shows the row's own status.
export function QueuedRunReason({ task, fallback }: { task: AgentTask; fallback: ReactNode }) {
  const reason = useQueuedRunReason(task);
  if (!reason) return fallback;
  const { short, detail } = reason;
  // In a narrow row the reason shrinks to a touch target before the issue key
  // does. The factor is large so the key loses no subpixel, which would add "…".
  // 49px keeps the target at 48px or more when the row sits on a part pixel.
  return (
    <Popover>
      <PopoverTrigger className="flex h-6 min-w-12.25 max-w-[70%] shrink-[9999] items-center gap-1 rounded-xs text-caption text-warning outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring">
        <span className="min-w-0 truncate">{short}</span>
        <ChevronDown aria-hidden="true" className="size-3 shrink-0 text-faint-foreground" />
      </PopoverTrigger>
      <PopoverContent align="end" className="gap-1 wrap-anywhere">
        <PopoverTitle>{short}</PopoverTitle>
        <PopoverDescription className="whitespace-pre-line text-caption">{detail.join("\n")}</PopoverDescription>
      </PopoverContent>
    </Popover>
  );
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

function useQueueWaitFacts() {
  const t = useClaimText();
  const locale = useLocale();
  return useCallback((wait: NonNullable<AgentTask["queue_wait"]>) => {
    const reason = wait.reason === "review_evidence_timeout" || wait.reason === "review_evidence_unavailable" ||
      wait.reason === "review_no_runtime" || wait.reason === "review_author_unknown" ||
      wait.reason === "claim_input_unavailable" || wait.reason === "review_checks" || wait.reason === "review_conflict" ? wait.reason : "claim_failed";
    const parts = [t(($) => $.claim_pause.task_wait[reason])];
    if (wait.attempts) parts.push(t(($) => $.claim_pause.task_wait.attempts, { count: wait.attempts }));
    const next = Date.parse(wait.next_try_at ?? "");
    if (Number.isFinite(next)) {
      const at = new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short" }).format(next);
      parts.push(t(($) => $.claim_pause.task_wait.next_try, { at }));
    }
    return parts;
  }, [t, locale]);
}

export function useQueueWaitText() {
  const facts = useQueueWaitFacts();
  return useCallback((wait: NonNullable<AgentTask["queue_wait"]>) => facts(wait).join(" · "), [facts]);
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
    const reason = queuedRunReason(task, runtime, active.get(task.runtime_id), agent, tasks, currentRuntimes);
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
