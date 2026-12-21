// @vitest-environment node
import { describe, expect, it } from "vitest";
import { parseRunPresetPreview } from "./run-presets";

const body = {
  policy_revision: "p1",
  runtime_id: "rt-1",
  current: { model: "m", effort: "low" },
  options: [{ tier: "eco", state: "available", model: "m", effort: "low", source: "eco-v1", servers: null, limits: {} }],
};

describe("parseRunPresetPreview", () => {
  it("keeps a well-formed comparison", () => {
    expect(parseRunPresetPreview(body).options[0]?.state).toBe("available");
  });

  it("reads an unknown state as unavailable and malformed fields as empty", () => {
    const parsed = parseRunPresetPreview({
      ...body,
      options: [{ tier: "eco", state: "turbo", model: 1, servers: "a", limits: "x" }],
    });
    expect(parsed.options[0]).toMatchObject({ state: "unavailable", model: "", servers: null, limits: {}, reason: "" });
  });

  it("rejects a body without options", () => {
    expect(() => parseRunPresetPreview({ policy_revision: "p1" })).toThrow(/Malformed response/);
  });
});
