// @vitest-environment node
import { describe, expect, it } from "vitest";
import { RuntimeOrderSchema } from "./runtime-order-schema";

describe("RuntimeOrderSchema", () => {
  it("fills optional fields and keeps an unknown reason", () => {
    const order = RuntimeOrderSchema.parse({
      entries: [{ runtime_id: "rt-1", blocked: "out_of_quota", custom_args: null }],
      last_move: { to_runtime_id: "rt-1", reason: "something_new" },
    });
    expect(order).toMatchObject({ enabled: false, held: false, last_move: { reason: "something_new", applied: false } });
    expect(order.entries[0]).toMatchObject({ blocked: "out_of_quota", custom_args: [], model: "" });
  });

  it("refuses a body without a readable list, so it cannot pass for an empty one", () => {
    expect(RuntimeOrderSchema.safeParse({ enabled: true }).success).toBe(false);
    expect(RuntimeOrderSchema.safeParse({ entries: [{ model: "x" }] }).success).toBe(false);
  });
});
