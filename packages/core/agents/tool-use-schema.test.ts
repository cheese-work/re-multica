// @vitest-environment node
import { describe, expect, it } from "vitest";
import { AgentToolUseSchema } from "./tool-use-schema";

describe("AgentToolUseSchema", () => {
  it("refuses an answer without readable counts, so it cannot pass for no use", () => {
    const item = { name: "github", runs: 2 };
    expect(AgentToolUseSchema.parse({ runs: 3, skills: [], servers: [item] }).servers).toEqual([{ id: "", ...item }]);
    expect(AgentToolUseSchema.safeParse({}).success).toBe(false);
    expect(AgentToolUseSchema.safeParse({ runs: 3, skills: [] }).success).toBe(false);
    expect(AgentToolUseSchema.safeParse({ runs: 3, skills: [{ name: "x" }], servers: [] }).success).toBe(false);
  });
});
