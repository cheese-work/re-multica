import type { Agent, AgentRuntime, AgentTask } from "@multica/core/types";
import { countActiveRuntimeTasks } from "../../issues/components/queued-agent-switch";

import { claim_pause as claimText } from "../../locales/en/runtimes.json";

type ClaimReason = keyof typeof claimText.reason;

function isClaimReason(value: string): value is ClaimReason {
  return Object.hasOwn(claimText.reason, value);
}

export function claimsStatus(runtime: AgentRuntime, active = 0): { reason: ClaimReason; since?: string } | null {
  const slots = runtime.daemon_slots;
  if (runtime.status === "offline") return { reason: "offline", since: runtime.last_seen_at ?? undefined };
  if (runtime.paused_at) return { reason: "paused", since: runtime.paused_at };
  if (slots?.claims_paused_reason) {
    const reason = isClaimReason(slots.claims_paused_reason) ? slots.claims_paused_reason : "unknown";
    return { reason, since: slots.claims_paused_since };
  }
  const quotaSince = runtime.metadata.provider_hold_since;
  if (typeof quotaSince === "string") return { reason: "quota", since: quotaSince };
  if (isRuntimeFull(runtime, active)) return { reason: "busy" };
  return runtime.runtime_mode === "local" && !slots?.claim_pause_reported ? { reason: "unknown" } : null;
}

export function queuedClaimReason(task: AgentTask, runtime: AgentRuntime | undefined, active = 0) {
  if (task.status !== "queued") return undefined;
  if (task.provider_wait_reason) return "quota";
  return runtime ? claimsStatus(runtime, active)?.reason : undefined;
}

export function claimWorkload(tasks: readonly AgentTask[]) {
  const queued = new Map<string, number>();
  for (const task of tasks) {
    if (task.status === "queued") queued.set(task.runtime_id, (queued.get(task.runtime_id) ?? 0) + 1);
  }
  return { queued, active: countActiveRuntimeTasks(tasks) };
}

export function waitingMachine(runtimes: readonly AgentRuntime[], agents: readonly Agent[], tasks: readonly AgentTask[]) {
  const runtimeById = new Map(runtimes.map((runtime) => [runtime.id, runtime]));
  const agentById = new Map(agents.map((agent) => [agent.id, agent]));
  const { active } = claimWorkload(tasks);
  const activeByAgent = new Map<string, AgentTask[]>();
  for (const task of tasks) {
    if (!isActive(task)) continue;
    const activeTasks = activeByAgent.get(task.agent_id) ?? [];
    activeTasks.push(task);
    activeByAgent.set(task.agent_id, activeTasks);
  }

  for (const task of tasks) {
    if (task.status !== "queued" || task.provider_wait_reason || task.restricted) continue;
    const runtime = runtimeById.get(task.runtime_id);
    const agent = agentById.get(task.agent_id);
    if (!runtime || !agent || agent.archived_at || runtime.runtime_mode !== "local") continue;
    const running = activeByAgent.get(agent.id) ?? [];
    if (agentLoad(task, agent, running, runtimes).full || running.some((other) => sameRunTarget(task, other))) continue;
    if (isRuntimeFull(runtime, active.get(runtime.id) ?? 0)) continue;
    const reason = claimsStatus(runtime)?.reason;
    if (reason && reason !== "unknown" && reason !== "busy") return { runtime, reason };
  }
  return null;
}

/**
 * The agent's own limit, counted as the server counts it: a run holds its slot
 * from dispatch, except on another machine that is offline. This page may not
 * see every machine. A run on an unseen one may not count, so it cannot prove
 * the limit, and `exact` is false.
 */
export function agentLoad(
  task: AgentTask,
  agent: Agent | undefined,
  tasks: readonly AgentTask[] = [],
  runtimes: readonly AgentRuntime[] = [],
) {
  const running = tasks.filter((other) => other.agent_id === task.agent_id && isActive(other));
  let active = 0;
  let exact = true;
  for (const other of running) {
    const status = other.runtime_id === task.runtime_id
      ? "online"
      : runtimes.find((runtime) => runtime.id === other.runtime_id)?.status;
    if (!status) exact = false;
    else if (status !== "offline") active++;
  }
  return {
    active,
    exact,
    max: agent?.max_concurrent_tasks ?? 0,
    full: Boolean(agent && active >= agent.max_concurrent_tasks),
    sameIssue: Boolean(task.issue_id) && running.some((other) => sameRunTarget(task, other)),
  };
}

function isActive(task: AgentTask) {
  return task.status === "running" || task.status === "dispatched" || task.status === "waiting_local_directory";
}

function sameRunTarget(a: AgentTask, b: AgentTask) {
  return a.issue_id === b.issue_id && a.chat_session_id === b.chat_session_id &&
    a.doc_id === b.doc_id && !a.autopilot_run_id && !b.autopilot_run_id;
}

function isRuntimeFull(runtime: AgentRuntime, active: number) {
  const slots = runtime.daemon_slots;
  return Boolean((slots && slots.active >= slots.max) ||
    (runtime.max_concurrent_tasks && active >= runtime.max_concurrent_tasks));
}
