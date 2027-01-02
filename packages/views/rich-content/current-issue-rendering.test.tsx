import { beforeEach, describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import type { ReactNode } from "react";
import type { Issue } from "@multica/core/types";
import { renderWithI18n } from "../test/i18n";
import { NavigationProvider } from "../navigation/context";
import type { NavigationAdapter } from "../navigation/types";
import {
  CurrentIssueRenderContextProvider,
  type CurrentIssueRenderContextValue,
} from "../issues/current-issue-render-context";

const resolvedIssues = vi.hoisted(() => ({
  current: null as Issue | null,
  other: null as Issue | null,
}));

vi.mock("../issues/hooks", () => ({
  useResolveIssueIdentifier: (identifier: string) => {
    if (identifier === "MUL-7") return resolvedIssues.current;
    if (identifier === "MUL-8") return resolvedIssues.other;
    return null;
  },
}));

vi.mock("../issues/components/issue-chip", () => ({
  useChipIssue: () => undefined,
  ISSUE_CHIP_CLASS: "issue-mention",
  IssueChip: ({
    issueId,
    children,
  }: {
    issueId: string;
    children?: ReactNode;
  }) => (
    <span
      data-testid="issue-chip"
      data-issue-id={issueId}
      data-current={children !== undefined ? "true" : "false"}
    >
      {children ?? issueId}
    </span>
  ),
}));

vi.mock("../issues/components/issue-hover-card", () => ({
  IssueHoverCard: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("../editor/link-hover-card", () => ({
  useLinkHover: () => ({}),
  LinkHoverCard: () => null,
}));

vi.mock("@multica/core/api", () => ({
  api: { getAttachmentTextContent: vi.fn() },
  PreviewTooLargeError: class extends Error {},
  PreviewUnsupportedError: class extends Error {},
}));

vi.mock("@multica/core/paths", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/paths")>()),
  useWorkspacePaths: () => ({
    issueDetail: (id: string) => `/acme/issues/${id}`,
    projectDetail: (id: string) => `/acme/projects/${id}`,
  }),
  useWorkspaceSlug: () => "acme",
}));

vi.mock("mermaid", () => ({
  default: { initialize: vi.fn(), render: vi.fn() },
}));

import { RichContent } from "./rich-content";
import { createIssueReferenceResolver } from "./issue-reference-links";

const APP_ORIGIN = "https://app.example";
const CURRENT_ID = "11111111-1111-4111-8111-111111111111";
const OTHER_ID = "22222222-2222-4222-8222-222222222222";
const CURRENT_CONTEXT: CurrentIssueRenderContextValue = {
  id: CURRENT_ID,
  identifier: "MUL-7",
};
const CONTENT = [
  `See [MUL-7](mention://issue/${CURRENT_ID})`,
  "MUL-8",
  `${APP_ORIGIN}/acme/issues/${OTHER_ID}.`,
].join(" and ");

/**
 * The self-reference written every other way it can be written, since a
 * reference reaches the mention card through a different resolution path per
 * form: the autolink preprocessor for bare prose, and the entity-link unfurl
 * for a pasted URL — which itself splits on whether "copy link" produced a
 * UUID or an identifier.
 *
 * Each pairs the self-reference with an other-issue reference on the SAME
 * path, so a failure here means the current-issue check stopped applying, not
 * that the path stopped resolving at all.
 */
const SELF_REFERENCE_FORMS: ReadonlyArray<readonly [string, string]> = [
  ["a bare identifier", "See MUL-7 and MUL-8."],
  [
    "a UUID URL",
    `See ${APP_ORIGIN}/acme/issues/${CURRENT_ID} and ${APP_ORIGIN}/acme/issues/${OTHER_ID}.`,
  ],
  [
    "an identifier URL",
    `See ${APP_ORIGIN}/acme/issues/MUL-7 and ${APP_ORIGIN}/acme/issues/MUL-8.`,
  ],
];

function makeIssue(id: string, identifier: string): Issue {
  return { id, identifier } as unknown as Issue;
}

function adapter(): NavigationAdapter {
  return {
    push: vi.fn(),
    replace: vi.fn(),
    back: vi.fn(),
    pathname: "/",
    searchParams: new URLSearchParams(),
    hash: "",
    getShareableUrl: (path) => `${APP_ORIGIN}${path}`,
  };
}

function renderContent(
  context?: CurrentIssueRenderContextValue,
  content = CONTENT,
) {
  return renderWithI18n(
    <NavigationProvider value={adapter()}>
      {context ? (
        <CurrentIssueRenderContextProvider value={context}>
          <RichContent content={content} />
        </CurrentIssueRenderContextProvider>
      ) : (
        <RichContent content={content} />
      )}
    </NavigationProvider>,
  );
}

beforeEach(() => {
  resolvedIssues.current = makeIssue(CURRENT_ID, "MUL-7");
  resolvedIssues.other = makeIssue(OTHER_ID, "MUL-8");
});

describe("RichContent current-issue rendering", () => {
  it("marks only the current UUID mention in a paragraph with two other references as current", () => {
    renderContent(CURRENT_CONTEXT);

    const chips = screen.getAllByTestId("issue-chip");
    expect(chips).toHaveLength(3);
    expect(chips.map((chip) => chip.getAttribute("data-issue-id"))).toEqual([
      CURRENT_ID,
      OTHER_ID,
      OTHER_ID,
    ]);
    expect(chips.map((chip) => chip.getAttribute("data-current"))).toEqual([
      "true",
      "false",
      "false",
    ]);
    expect(chips[0]).toHaveTextContent("This issue · MUL-7");
  });

  it.each(SELF_REFERENCE_FORMS)(
    "marks the current issue written as %s, and only it, as current",
    (_form, content) => {
      renderContent(CURRENT_CONTEXT, content);

      const chips = screen.getAllByTestId("issue-chip");
      expect(chips.map((chip) => chip.getAttribute("data-issue-id"))).toEqual([
        CURRENT_ID,
        OTHER_ID,
      ]);
      expect(chips.map((chip) => chip.getAttribute("data-current"))).toEqual([
        "true",
        "false",
      ]);
      expect(chips[0]).toHaveTextContent("This issue · MUL-7");
    },
  );

  it("keeps every chip on regular content without a current-issue provider", () => {
    renderContent();

    const chips = screen.getAllByTestId("issue-chip");
    expect(chips).toHaveLength(3);
    for (const chip of chips) {
      expect(chip).toHaveAttribute("data-current", "false");
    }
  });
});

it("links unique issue references in prose and inline code, skipping fenced code and links", () => {
  const content = [
    "See 11111111, `499f152f`, 22222222, deadbeef, abcdef99, and f2222222.",
    "",
    "See 11111111-1111-4111-8111-111111111111, `11111111-1111-4111-8111-111111111111`.",
    "Also 11111111-1111-4111, `11111111-1111-4111`, 11111111-ffff, and 22222222-000.",
    "",
    "[11111111-1111-4111](/existing) https://example.com/11111111-1111-4111",
    "",
    "```text",
    "11111111-1111-4111",
    "```",
  ].join("\n");
  const resolveReference = createIssueReferenceResolver([
    { id: "11111111-1111-4111-8111-111111111111", kind: "comment", label: "Ada · Earlier comment", href: "/acme/issues/MUL-7#comment-11111111-1111-4111-8111-111111111111" },
    { id: "f1111111-0000", sha256: "499f152fabc", kind: "file", label: "release-plan.md", href: "/api/attachments/f1111111-0000/download" },
    { id: "f2222222-0000", sha256: "499f152fabc", kind: "file", label: "old-plan.md", href: "/api/attachments/f2222222-0000/download" },
    { id: "22222222-0000", kind: "comment", href: "/acme/issues/MUL-7#comment-22222222-0000" },
    { id: "22222222-0001", kind: "comment", href: "/acme/issues/MUL-7#comment-22222222-0001" },
    { id: "abcdef99-0000", kind: "run", href: "/acme/issues/MUL-7#comment-abcdef99-0000" },
  ]);
  const { container } = renderWithI18n(
    <NavigationProvider value={adapter()}>
      <RichContent content={content} resolveReference={resolveReference} />
    </NavigationProvider>,
  );
  const chips = Array.from(container.querySelectorAll("a[data-issue-reference]"));
  expect(chips.map((link) => link.textContent)).toEqual([
    "Ada · Earlier comment", "release-plan.md", "abcdef99", "old-plan.md",
    ...Array<string>(4).fill("Ada · Earlier comment"),
  ]);
  expect(chips.slice(4).map((link) => link.getAttribute("href"))).toEqual(
    Array<string>(4).fill("/acme/issues/MUL-7#comment-11111111-1111-4111-8111-111111111111"),
  );
  expect(container).toHaveTextContent("11111111-ffff, and 22222222-000.");
  expect(screen.getByRole("link", { name: "release-plan.md" })).toHaveAttribute("href", "/api/attachments/f1111111-0000/download");
  expect(screen.getByRole("link", { name: "old-plan.md" })).toHaveAttribute("href", "/api/attachments/f2222222-0000/download");
  expect(container.querySelector("pre")).toHaveTextContent("11111111-1111-4111");
  expect(container.querySelector('a[href="/existing"]')).toHaveTextContent("11111111-1111-4111");
  expect(container.querySelector('a[href="https://example.com/11111111-1111-4111"]')).toBeInTheDocument();
});

it("keeps legacy uploads addressable by ID and rejects digest collisions with comments", () => {
  const legacy = { id: "abcdef12-0000", kind: "file", href: "/legacy" } as const;
  const resolve = createIssueReferenceResolver([legacy]);
  expect(resolve("499f152f")).toBeUndefined();
  expect(resolve("abcdef12")?.href).toBe("/legacy");

  const uploaded = { ...legacy, sha256: "499f152f".padEnd(64, "0") };
  const resolveWithComment = createIssueReferenceResolver([
    uploaded,
    { id: "499f152f-1111", kind: "comment", href: "#comment" },
  ]);
  expect(resolveWithComment("499f152f")).toBeUndefined();
  expect(resolveWithComment("499f152f0")?.href).toBe("/legacy");
  expect(resolveWithComment("499f152f-0")).toBeUndefined();
});

it("preserves a highlighted code selection when issue references refresh", () => {
  const content = "See abcdef99.\n\n```javascript\nconst value = 42;\n```";
  const navigation = adapter();
  const renderContent = (label: string) => (
    <NavigationProvider value={navigation}>
      <RichContent
        content={content}
        resolveReference={createIssueReferenceResolver([
          { id: "abcdef99-0000", kind: "run", label, href: "#comment-abcdef99-0000" },
        ])}
      />
    </NavigationProvider>
  );
  const { container, rerender } = renderWithI18n(renderContent("Old run label"));
  expect(screen.getByRole("link", { name: "Old run label" })).toBeInTheDocument();
  const keyword = container.querySelector("pre code .hljs-keyword")!;
  const selection = window.getSelection()!;
  const range = document.createRange();
  range.selectNodeContents(keyword);
  selection.addRange(range);
  try {
    expect(selection.toString()).toBe("const");
    rerender(renderContent("Updated run label"));
    expect(screen.getByRole("link", { name: "Updated run label" })).toBeInTheDocument();
    expect(container.querySelector("pre code .hljs-keyword")).toBe(keyword);
    expect(selection.toString()).toBe("const");
  } finally {
    selection.removeAllRanges();
  }
});
