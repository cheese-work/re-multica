// @vitest-environment node
import { describe, expect, it } from "vitest";
import { DaemonMirrorSummarySchema, mirrorMachineStatus } from "./mirror";

const PIN = "0.17.0-20261221-0830";

describe("mirrorMachineStatus", () => {
  it.each([
    // The RC-263 regression cases: cedar-02 stale, birch-03 offline, dev build unknown.
    ["0.17.0-20261220-2145", true, "stale"],
    ["0.17.0-20261220-2145", false, "offline"],
    ["dev", true, "unknown"],
    [PIN, true, "up_to_date"],
    [`v${PIN}`, true, "up_to_date"],
    // A plain release never counts as the pinned fork build.
    ["0.17.0", true, "stale"],
    ["0.16.9-20270101-0000", true, "stale"],
    ["0.17.0-20261222-0900", true, "ahead"],
    ["0.18.0", true, "ahead"],
    ["v0.2.15-235-gdaf0e935", true, "unknown"],
    ["0.17.00-20261221-0830", true, "unknown"],
    [null, true, "unknown"],
  ] as const)("%s (online %s) is %s", (installed, online, want) => {
    expect(mirrorMachineStatus(installed, PIN, online)).toBe(want);
  });

  it.each([
    // 2026 is not a leap year; hours and minutes must exist, as Go's time.Parse requires.
    ["0.17.0-20260229-0830", "unknown"],
    ["0.17.0-20261321-0830", "unknown"],
    ["0.17.0-20261200-0830", "unknown"],
    ["0.17.0-20261221-2430", "unknown"],
    ["0.17.0-20261221-0860", "unknown"],
    // Valid leap-day control: 2028 is a leap year.
    ["0.17.0-20280229-0830", "ahead"],
  ] as const)("validates the installed stamp %s as %s (RC-231 review)", (installed, want) => {
    expect(mirrorMachineStatus(installed, PIN, true)).toBe(want);
  });

  it("never reports fresh for identical impossible stamps (RC-231 review)", () => {
    expect(mirrorMachineStatus("0.17.0-20260229-0830", "0.17.0-20260229-0830", true)).toBe("unknown");
    expect(mirrorMachineStatus("0.17.0-20261221-2460", "0.17.0-20261221-2460", true)).toBe("unknown");
    expect(mirrorMachineStatus("0.17.0-20280229-0830", "0.17.0-20280229-0830", true)).toBe("up_to_date");
  });

  it("never reports fresh against a pin it cannot read", () => {
    expect(mirrorMachineStatus(PIN, "0.17.0", true)).toBe("unknown");
    expect(mirrorMachineStatus(PIN, "", true)).toBe("unknown");
  });
});

describe("DaemonMirrorSummarySchema", () => {
  it("keeps a served pin", () => {
    expect(
      DaemonMirrorSummarySchema.parse({
        state: "serving",
        version: PIN,
        source: "example/fork",
        targets: ["linux/amd64"],
      }),
    ).toEqual({ state: "serving", version: PIN, source: "example/fork", targets: ["linux/amd64"] });
  });

  it("reads an unknown state as unavailable instead of serving", () => {
    expect(DaemonMirrorSummarySchema.parse({ state: "rebuilding", version: PIN }).state).toBe(
      "unavailable",
    );
  });
});
