// @vitest-environment node
import { describe, expect, it } from "vitest";
import { parseWithFallback } from "../api/schema";
import { AgentRuntimeSchema, EMPTY_RUNTIME } from "./schema";

describe("runtime sharing response contract", () => {
  it("preserves grants from a new server and defaults missing grants to empty", () => {
    const member = "11111111-1111-4111-8111-111111111111";
    expect(AgentRuntimeSchema.parse({ id: "r", workspace_id: "w", shared_with: [member] }).shared_with).toEqual([member]);
    expect(AgentRuntimeSchema.parse({ id: "r", workspace_id: "w" }).shared_with).toEqual([]);
  });
  it.each([null, "all", [123], ["not-a-uuid"]])("fails closed for malformed grants: %j", (shared_with) => {
    expect(AgentRuntimeSchema.parse({ id: "r", workspace_id: "w", shared_with }).shared_with).toEqual([]);
  });
  it("falls back safely for a malformed runtime", () => {
    expect(parseWithFallback({ id: 123 }, AgentRuntimeSchema, EMPTY_RUNTIME, { endpoint: "test" })).toEqual(EMPTY_RUNTIME);
  });
});

describe("runtime concurrency cap response contract", () => {
  it("preserves a cap from a new server", () => {
    expect(AgentRuntimeSchema.parse({ id: "r", workspace_id: "w", max_concurrent_tasks: 2 }).max_concurrent_tasks).toBe(2);
  });
  it("treats an older server that omits the field as no cap", () => {
    expect(AgentRuntimeSchema.parse({ id: "r", workspace_id: "w" }).max_concurrent_tasks).toBeNull();
  });
  it("keeps an explicit null as no cap", () => {
    expect(AgentRuntimeSchema.parse({ id: "r", workspace_id: "w", max_concurrent_tasks: null }).max_concurrent_tasks).toBeNull();
  });
  it.each(["2", 1.5, true, {}, [1]])("degrades a malformed cap to no cap without dropping the runtime: %j", (max_concurrent_tasks) => {
    const parsed = AgentRuntimeSchema.parse({ id: "r", workspace_id: "w", name: "Claude", max_concurrent_tasks });
    expect(parsed.max_concurrent_tasks).toBeNull();
    expect(parsed.name).toBe("Claude");
  });
});

describe("runtime daemon slots response contract", () => {
  const base = { id: "r", workspace_id: "w" };
  it("keeps reported slots and tolerates an older server", () => {
    const daemon_slots = { max: 10, active: 2, pending_max: 24 };
    expect(AgentRuntimeSchema.parse({ ...base, daemon_slots }).daemon_slots).toEqual(daemon_slots);
    expect(AgentRuntimeSchema.parse(base).daemon_slots).toBeUndefined();
  });
  it("preserves the daemon's claim status and pause timestamp", () => {
    const daemon_slots = {
      max: 10,
      active: 0,
      claim_pause_reported: true,
      claims_paused_reason: "low_disk",
      claims_paused_since: "2026-12-31T01:56:00Z",
    };
    expect(AgentRuntimeSchema.parse({ ...base, daemon_slots }).daemon_slots).toEqual(daemon_slots);
  });
  it.each([null, "10", { max: "10", active: 0 }, { active: 1 }])("drops malformed slots without dropping the runtime: %j", (daemon_slots) => {
    const parsed = AgentRuntimeSchema.parse({ ...base, name: "Claude", daemon_slots });
    expect(parsed.daemon_slots).toBeUndefined();
    expect(parsed.name).toBe("Claude");
  });
});
