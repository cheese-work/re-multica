// @vitest-environment node
import { describe, expect, it } from "vitest";
import { linksOf, parseMap } from "./component-map";

const ISSUE = "11111111-2222-4333-8444-555555555555";
const DOC = "66666666-7777-4888-9999-000000000000";

describe("linksOf", () => {
  it("sorts a cell into issues, docs and web links", () => {
    const cell = `[DEMO-1](mention://issue/${ISSUE}), [Cart \\[v2\\]](mention://doc/${DOC}) and [demo](https://example.com/a_(b))`;
    expect(linksOf(cell)).toEqual({
      issues: [{ id: ISSUE, label: "DEMO-1" }],
      docs: [{ id: DOC, label: "Cart [v2]" }],
      web: [{ url: "https://example.com/a_(b)", label: "demo" }],
    });
  });

  it("drops anything that is not a mention or an http link", () => {
    const cell = "[x](javascript:alert(1)) [y](mention://issue/nope) [z](mention://agent/" + ISSUE + ") plain -";
    expect(linksOf(cell)).toEqual({ issues: [], docs: [], web: [] });
  });
});

describe("parseMap", () => {
  it("is null for a doc without a map id", () => {
    expect(parseMap("# Release runbook\n\n| Id | Name |\n| --- | --- |")).toBeNull();
  });
});
