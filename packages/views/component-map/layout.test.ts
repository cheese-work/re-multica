// @vitest-environment node
import { describe, expect, it } from "vitest";
import { parseMap } from "@multica/core/docs/component-map";
import { storefrontMap } from "./fixtures";
import { BOX, layoutGraph, layoutRows, neighbourInDirection } from "./layout";

describe("rows layout", () => {
  const drawing = layoutRows(parseMap(storefrontMap("rows"))!);
  const at = (id: string) => drawing.boxes.get(`storefront/${id}`)!;

  it("puts each group on one row and turns the second row around", () => {
    expect(at("cart").y).toBe(at("catalog").y);
    expect(at("cart").x).toBeGreaterThanOrEqual(at("catalog").x + BOX.width);
    expect(at("orders").y).toBeGreaterThanOrEqual(at("catalog").y + BOX.height);
    // The first box of an odd row sits at its right end.
    expect(at("orders").x).toBe(at("cart").x);
  });

  it("draws only the edges inside the map, and holds every box", () => {
    expect(drawing.arrows.map((a) => a.label)).toEqual(["product", "basket"]);
    for (const box of drawing.boxes.values()) {
      expect(box.x + BOX.width).toBeLessThanOrEqual(drawing.width);
      expect(box.y + BOX.height).toBeLessThanOrEqual(drawing.height);
    }
  });

  it("walks to the connected box that lies in the arrow's direction", () => {
    expect(neighbourInDirection(drawing, "storefront/catalog", "ArrowRight")).toBe("storefront/cart");
    expect(neighbourInDirection(drawing, "storefront/cart", "ArrowDown")).toBe("storefront/orders");
    expect(neighbourInDirection(drawing, "storefront/catalog", "ArrowUp")).toBeNull();
  });
});

describe("dagre layout", () => {
  it.each(["TB", "LR"] as const)("orders connected boxes along %s", async (direction) => {
    const drawing = await layoutGraph(parseMap(storefrontMap(direction))!);
    const axis = direction === "TB" ? "y" : "x";
    const [catalog, cart, orders] = ["catalog", "cart", "orders"].map((id) => drawing.boxes.get(`storefront/${id}`)![axis]);
    expect(catalog!).toBeLessThan(cart!);
    expect(cart!).toBeLessThan(orders!);
    expect(drawing.arrows.every((a) => a.path.startsWith("M") && !a.path.includes("NaN"))).toBe(true);
    expect(drawing.width).toBeGreaterThanOrEqual(BOX.width);
  });
});
