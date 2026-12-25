import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Label } from "@multica/core/types";
import { IssueStoppedMarker, withoutStoppedMark } from "./issue-stopped-marker";

const label = (id: string, name: string) => ({ id, name, color: "#dc2626" }) as Label;
const stopped = label("1", "Stopped (auto)");
const bug = label("2", "bug");

describe("IssueStoppedMarker", () => {
  it("shows the stopped mark only when the issue carries it", () => {
    const { container, rerender } = render(<IssueStoppedMarker issue={{ labels: [bug] }} />);
    expect(container.textContent).toBe("");
    rerender(<IssueStoppedMarker issue={{ labels: [bug, stopped] }} />);
    expect(screen.getByText("Stopped (auto)")).toBeTruthy();
  });

  it("keeps the mark out of the label list so it never shows twice", () => {
    expect(withoutStoppedMark([stopped, bug])).toEqual([bug]);
    expect(withoutStoppedMark()).toEqual([]);
  });
});
