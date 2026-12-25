// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { Label } from "@multica/core/types";
import { boardLabels, STOPPED_ISSUE_LABEL } from "./stopped-label";

const label = (name: string) => ({ id: name, name }) as Label;
const names = (labels: Label[]) => labels.map((l) => l.name);

describe("boardLabels", () => {
  const labels = [label("bug"), label("ui"), label(STOPPED_ISSUE_LABEL)];

  it("keeps the stopped mark when labels are hidden", () => {
    expect(names(boardLabels(labels, false))).toEqual([STOPPED_ISSUE_LABEL]);
  });

  it("puts the stopped mark first so it is not folded into +N", () => {
    expect(names(boardLabels(labels, true))).toEqual([STOPPED_ISSUE_LABEL, "bug", "ui"]);
  });
});
