import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderWithI18n } from "../../test/i18n";
import { GitHubFeedbackLine, githubFeedbackOf } from "./comment-github-feedback";

const review = "https://github.com/acme/web/pull/218#pullrequestreview-10";

describe("githubFeedbackOf", () => {
  it("reads the server-stamped label", () => {
    expect(githubFeedbackOf({ actor_source: "github", actor_source_label: `changes_requested nia-c ${review}` })).toEqual({
      kind: "changes_requested",
      login: "nia-c",
      url: review,
      origin: "https://github.com",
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
    { actor_source: "github", actor_source_label: "approved nia-c https://github.com:abc/acme/web/pull/218#x" },
    { actor_source: "github", actor_source_label: "approved nia-c https://user@github.com/acme/web/pull/218#x" },
    { actor_source: "github", actor_source_label: "approved nia-c https://github.com:123456/acme/web/pull/218#x" },
  ])("treats %o as an ordinary comment", (entry) => {
    expect(githubFeedbackOf(entry)).toBeNull();
  });
});

describe("GitHubFeedbackLine", () => {
  it.each([
    ["approved", "Approved"],
    ["changes_requested", "Changes requested"],
    ["review_comment", "Review comment"],
    ["pr_comment", "PR comment"],
  ])("shows the %s badge and links to the item on GitHub", (kind, label) => {
    const feedback = githubFeedbackOf({ actor_source: "github", actor_source_label: `${kind} sol-p ${review}` })!;
    renderWithI18n(<GitHubFeedbackLine feedback={feedback} external={false} />);
    expect(screen.getByText(label)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "GitHub · web #218" })).toHaveAttribute("href", review);
    expect(screen.getByRole("link", { name: "@sol-p" })).toHaveAttribute("href", "https://github.com/sol-p");
    expect(screen.queryByText("External")).toBeNull();
    expect(screen.getByText(label).parentElement).toHaveClass("shrink-0");
  });

  it("marks an unlinked author External and links the login on the same host", () => {
    const feedback = githubFeedbackOf({ actor_source: "github", actor_source_label: "pr_comment river-7 https://ghe.example.com:8443/acme/web/pull/218#issuecomment-3" })!;
    renderWithI18n(<GitHubFeedbackLine feedback={feedback} external />);
    expect(screen.getByText("External")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "@river-7" })).toHaveAttribute("href", "https://ghe.example.com:8443/river-7");
    expect(screen.getByRole("link", { name: "@river-7" })).toHaveClass("shrink-0");
  });
});
