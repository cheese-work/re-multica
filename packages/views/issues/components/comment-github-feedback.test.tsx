import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderWithI18n } from "../../test/i18n";
import { GitHubFeedbackAuthor, GitHubFeedbackLine, githubFeedbackOf } from "./comment-github-feedback";

const review = "https://github.com/acme/web/pull/218#pullrequestreview-10";

describe("githubFeedbackOf", () => {
  it("reads the server-stamped label", () => {
    expect(githubFeedbackOf({ actor_source: "github", actor_source_label: `changes_requested nia-c ${review}` })).toEqual({
      kind: "changes_requested",
      login: "nia-c",
      url: review,
      repo: "web",
      number: "218",
    });
  });

  it.each([
    { actor_source: "mcp", actor_source_label: `approved nia-c ${review}` },
    { actor_source: "github", actor_source_label: null },
    { actor_source: "github", actor_source_label: `merged nia-c ${review}` },
    { actor_source: "github", actor_source_label: `toString nia-c ${review}` },
    { actor_source: "github", actor_source_label: "approved nia-c javascript:alert(1)#x" },
    { actor_source: "github", actor_source_label: `approved nia-c ${review} extra` },
  ])("treats %o as an ordinary comment", (entry) => {
    expect(githubFeedbackOf(entry)).toBeNull();
  });
});

describe("GitHub feedback UI", () => {
  it("shows the kind badge and links to the item on GitHub", () => {
    const feedback = githubFeedbackOf({ actor_source: "github", actor_source_label: `approved sol-p ${review}` })!;
    renderWithI18n(<GitHubFeedbackLine feedback={feedback} />);
    expect(screen.getByText("Approved")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "GitHub · web #218" })).toHaveAttribute("href", review);
  });

  it("labels an unlinked author as External and a member by login", () => {
    const feedback = githubFeedbackOf({ actor_source: "github", actor_source_label: `review_comment river-7 ${review}` })!;
    const { rerender } = renderWithI18n(<GitHubFeedbackAuthor feedback={feedback} external />);
    expect(screen.getByText("External")).toBeInTheDocument();
    rerender(<GitHubFeedbackAuthor feedback={feedback} external={false} />);
    expect(screen.getByText("@river-7")).toBeInTheDocument();
  });
});
