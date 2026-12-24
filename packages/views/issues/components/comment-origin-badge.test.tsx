import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderWithI18n } from "../../test/i18n";
import { CommentOriginBadge } from "./comment-origin-badge";

describe("CommentOriginBadge", () => {
  it.each([
    ["session", "In app"],
    ["token", "Via token"],
  ])("labels a %s comment", (actorSource, label) => {
    renderWithI18n(<CommentOriginBadge entry={{ actor_source: actorSource }} />);
    expect(screen.getByText(label)).toBeInTheDocument();
  });

  it.each([undefined, null, "mcp", "something-new"])("renders nothing for %s", (actorSource) => {
    const { container } = renderWithI18n(<CommentOriginBadge entry={{ actor_source: actorSource }} />);
    expect(container.firstChild).toBeNull();
  });
});
