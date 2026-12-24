// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { AgentRuntime } from "../types";
import { daemonSlotsRefetchInterval } from "./queries";

const runtimes = (...slots: AgentRuntime["daemon_slots"][]) =>
  slots.map((daemon_slots) => ({ daemon_slots }) as AgentRuntime);

// The daemon's heartbeat changes slots without any realtime event.
describe("daemonSlotsRefetchInterval", () => {
  it("does not poll without daemon slots", () => {
    expect(daemonSlotsRefetchInterval(undefined)).toBe(false);
    expect(daemonSlotsRefetchInterval(runtimes(undefined))).toBe(false);
  });
  it("polls slowly for use and quickly while a change is pending", () => {
    expect(daemonSlotsRefetchInterval(runtimes(undefined, { max: 10, active: 1 }))).toBe(30_000);
    expect(daemonSlotsRefetchInterval(runtimes({ max: 10, active: 1, pending_max: 24 }))).toBe(3_000);
  });
});
