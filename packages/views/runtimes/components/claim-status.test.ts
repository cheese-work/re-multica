// @vitest-environment node
import { describe, expect, it } from "vitest";
import { AgentTaskSchema } from "@multica/core/api/schemas";
import type { Agent, AgentRuntime, AgentTask } from "@multica/core/types";
import { agentLoad, claimsStatus, claimWorkload, queuedClaimReason, waitingMachine } from "./claim-status";

const since = "2026-12-31T01:56:00Z";
const runtime: AgentRuntime = {
  id: "codex", workspace_id: "ws", daemon_id: "daemon-a", status: "online", metadata: { host_id: "host" },
  runtime_mode: "local", name: "Codex", provider: "codex", launch_header: "", device_info: "",
  owner_id: null, visibility: "public", shared_with: [], last_seen_at: null, created_at: "", updated_at: "",
  daemon_slots: { max: 4, active: 0, claim_pause_reported: true },
};
const agent = { id: "agent", runtime_id: runtime.id, max_concurrent_tasks: 1 } as Agent;
const task = AgentTaskSchema.parse({ id: "run", agent_id: agent.id, runtime_id: runtime.id, status: "queued" }) as AgentTask;

describe("claim warnings", () => {
  it.each(["low_disk", "low_memory", "update_hold"])("shows %s and when it began", (reason) => {
    const paused = { ...runtime, daemon_slots: { max: 4, active: 0, claims_paused_reason: reason, claims_paused_since: since } };
    expect(claimsStatus(paused)).toEqual({ reason, since });
    expect(waitingMachine([paused], [agent], [task])).toEqual({ runtime: paused, reason });
    expect(waitingMachine([runtime], [agent], [task])).toBeNull();
  });

  it("uses existing operator pause, reachability, slot and quota data", () => {
    expect(claimsStatus({ ...runtime, paused_at: since })).toEqual({ reason: "paused", since });
    expect(claimsStatus({ ...runtime, status: "offline", last_seen_at: since })).toEqual({ reason: "offline", since });
    expect(claimsStatus({ ...runtime, daemon_slots: { max: 4, active: 4 } })).toEqual({ reason: "busy" });
    expect(claimsStatus({ ...runtime, max_concurrent_tasks: 1 }, 1)).toEqual({ reason: "busy" });
    expect(claimsStatus({ ...runtime, metadata: { provider_hold_since: since } })).toEqual({ reason: "quota", since });
    expect(queuedClaimReason({ ...task, provider_wait_reason: "budget limit" }, runtime)).toBe("quota");
  });

  it("does not guess whether an older daemon is accepting new work", () => {
    const legacy = { ...runtime, daemon_slots: { max: 4, active: 0 } };
    expect(claimsStatus(legacy)).toEqual({ reason: "unknown" });
    expect(waitingMachine([legacy], [agent], [task])).toBeNull();
  });

  it("attributes waiting work to the exact daemon with no need for host metrics", () => {
    const other = { ...runtime, id: "claude", daemon_id: "daemon-b", paused_at: since };
    const rerouted = { ...task, runtime_id: other.id };
    expect(claimWorkload([rerouted]).queued).toEqual(new Map([[other.id, 1]]));
    expect(waitingMachine([runtime, other], [agent], [rerouted])?.runtime.daemon_id).toBe("daemon-b");
    expect(waitingMachine([runtime, other], [agent], [task])).toBeNull();
    expect(claimsStatus({ ...other, metadata: { ...other.metadata, free_disk_gb: 123 } })).toEqual(claimsStatus(other));
  });

  it("counts the agent's runs as the scheduler does when it moved off a lost machine", () => {
    const old = { ...runtime, id: "old" };
    const lost: AgentRuntime = { ...old, status: "offline" };
    const queued = { ...task, issue_id: "issue-b" };
    const tasks = [queued, { ...task, id: "stuck", issue_id: "issue-a", runtime_id: old.id, status: "running" as const }];
    expect(agentLoad(queued, agent, tasks, [runtime, old])).toMatchObject({ active: 1, exact: true, full: true });
    expect(agentLoad(queued, agent, tasks, [runtime, lost])).toMatchObject({ active: 0, exact: true, full: false });
    // A machine this page cannot see may be lost, so its run proves nothing.
    expect(agentLoad(queued, agent, tasks, [runtime])).toMatchObject({ active: 0, exact: false, full: false });
    // The run's own machine always counts, as it does for the scheduler.
    expect(agentLoad({ ...queued, runtime_id: old.id }, agent, tasks, [lost])).toMatchObject({ active: 1, full: true });

    const paused = { ...runtime, paused_at: since };
    expect(waitingMachine([paused, old], [agent], tasks)).toBeNull();
    expect(waitingMachine([paused, lost], [agent], tasks)).toEqual({ runtime: paused, reason: "paused" });
  });

  it("suppresses the workspace warning when another known gate also blocks the run", () => {
    const paused = { ...runtime, paused_at: since };
    expect(waitingMachine([paused], [agent], [{ ...task, provider_wait_reason: "budget limit" }])).toBeNull();
    expect(waitingMachine([paused], [agent], [task, { ...task, id: "active", status: "running" }])).toBeNull();
    expect(waitingMachine([paused], [agent], [{ ...task, status: "deferred" }])).toBeNull();
  });
});
