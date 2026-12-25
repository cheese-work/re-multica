// @vitest-environment node
import { describe, expect, it } from "vitest";
import { MachineShutdownStateSchema } from "./schemas";

describe("MachineShutdownStateSchema", () => {
  it("rejects an incomplete or mistyped answer, so it can never read as safe", () => {
    const free = { running: 0, taking_work: false, elsewhere: false };
    expect(MachineShutdownStateSchema.safeParse(free).success).toBe(true);
    expect(MachineShutdownStateSchema.safeParse({}).success).toBe(false);
    expect(MachineShutdownStateSchema.safeParse({ ...free, elsewhere: undefined }).success).toBe(false);
    expect(MachineShutdownStateSchema.safeParse({ ...free, running: "0" }).success).toBe(false);
  });
});
