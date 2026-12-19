// @vitest-environment node
import { describe, expect, it } from "vitest";
import { commentAuthorName, externalGitHubName, githubFeedbackOf } from "./github-feedback";

const review = "https://github.com/acme/web/pull/218#pullrequestreview-10";
const ZERO = "00000000-0000-0000-0000-000000000000";
const lookup = (type: string | null | undefined, id: string | null | undefined) =>
  type === "member" && id === "user-nia" ? "Nia Chen" : "Squad";

describe("githubFeedbackOf", () => {
  it.each([
    ["approved", "Approved"],
    ["changes_requested", "Changes requested"],
    ["review_comment", "Review comment"],
    ["pr_comment", "PR comment"],
  ])("reads the %s label stamped by the server", (kind) => {
    expect(githubFeedbackOf({ actor_source: "github", actor_source_label: `${kind} nia-c ${review}` })).toEqual({
      kind,
      login: "nia-c",
      url: review,
      repo: "web",
      number: "218",
    });
  });

  it.each([
    { actor_source: undefined, actor_source_label: undefined },
    { actor_source: "mcp", actor_source_label: `approved nia-c ${review}` },
    { actor_source: "github", actor_source_label: null },
    { actor_source: "github", actor_source_label: "" },
    { actor_source: "github", actor_source_label: `merged nia-c ${review}` },
    { actor_source: "github", actor_source_label: `toString nia-c ${review}` },
    { actor_source: "github", actor_source_label: "approved nia-c javascript:alert(1)#x" },
    { actor_source: "github", actor_source_label: "approved nia-c http://github.com/acme/web/pull/218#x" },
    { actor_source: "github", actor_source_label: "approved nia-c https://github.com/acme/web/issues/218#x" },
    { actor_source: "github", actor_source_label: `approved nia-c ${review} extra` },
    { actor_source: "github", actor_source_label: `approved  ${review}` },
  ])("keeps %o an ordinary comment", (entry) => {
    expect(githubFeedbackOf(entry)).toBeNull();
  });
});

describe("comment author identity", () => {
  const external = { actor_type: "system", actor_id: ZERO, actor_source: "github", actor_source_label: `approved nia-c ${review}` };
  const linked = { ...external, actor_type: "member", actor_id: "user-nia", actor_name: "Nia Chen" };

  it("names an unlinked author by login, never as System or Squad", () => {
    expect(externalGitHubName(external)).toBe("@nia-c");
    expect(commentAuthorName(external, lookup)).toBe("@nia-c");
  });

  it("keeps the member the server resolved in this workspace", () => {
    expect(externalGitHubName(linked)).toBeNull();
    expect(commentAuthorName(linked, lookup)).toBe("Nia Chen");
  });

  it("does not turn a login into a member in a second workspace", () => {
    // Same GitHub login, but the server found no unique member here.
    const secondWorkspace = { ...external, actor_name: undefined };
    expect(commentAuthorName(secondWorkspace, lookup)).toBe("@nia-c");
  });

  it("leaves ordinary and malformed comments on the existing name path", () => {
    expect(commentAuthorName({ actor_type: "member", actor_id: "user-nia" }, lookup)).toBe("Nia Chen");
    expect(commentAuthorName({ actor_type: "member", actor_id: "x", actor_name: "Old Name" }, lookup)).toBe("Old Name");
    expect(commentAuthorName({ ...external, actor_source_label: "approved nia-c not-a-url" }, lookup)).toBe("Squad");
  });
});
