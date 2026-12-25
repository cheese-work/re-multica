// @vitest-environment node
import { describe, expect, it } from "vitest";
import { MachineRunsResponseSchema, MachineShutdownStateSchema } from "./schemas";

describe("MachineShutdownStateSchema", () => {
  it("rejects an incomplete or mistyped answer, so it can never read as safe", () => {
    const free = { running: 0, taking_work: false, elsewhere: false };
    expect(MachineShutdownStateSchema.safeParse(free).success).toBe(true);
    expect(MachineShutdownStateSchema.safeParse({}).success).toBe(false);
    expect(MachineShutdownStateSchema.safeParse({ ...free, elsewhere: undefined }).success).toBe(false);
    expect(MachineShutdownStateSchema.safeParse({ ...free, running: "0" }).success).toBe(false);
  });
});

describe("MachineRunsResponseSchema", () => {
  it("keeps a run with unknown values and rejects an answer without a list", () => {
    const run = { task_id: "t", agent_id: "a", state: "new_state", stays_reason: "new_reason" };
    expect(MachineRunsResponseSchema.parse({ runs: [run] }).runs[0]).toEqual({
      ...run, issue_id: null, issue_number: null, issue_title: null, backup_runtime_id: null,
    });
    expect(MachineRunsResponseSchema.safeParse({}).success).toBe(false);
    expect(MachineRunsResponseSchema.safeParse({ runs: [{ agent_id: "a" }] }).success).toBe(false);
  });
});
