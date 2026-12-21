import { describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import { forwardRef, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { TimelineEntry } from "@multica/core/types";
import { renderWithI18n } from "../../test/i18n";

// Same module boundary as comment-card-deleted.test.tsx; getActorName answers "Ada".
vi.mock("@multica/core/permissions", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/permissions")>()),
  useIsGuest: () => false,
}));
vi.mock("@multica/core/api", () => ({
  api: { uploadFile: vi.fn() },
  dispatchReasonCode: () => undefined,
  errorCode: () => undefined,
}));

vi.mock("../../navigation", () => ({
  useNavigation: () => ({
    push: vi.fn(),
    pathname: "/acme/issues",
    getShareableUrl: (p: string) => `https://app.example${p}`,
  }),
}));

vi.mock("@multica/core/workspace/hooks", () => ({
  useActorName: () => ({ getActorName: () => "Ada" }),
}));

vi.mock("../../common/actor-avatar", () => ({
  ActorAvatar: () => null,
}));

vi.mock("../hooks/use-comment-trigger-preview", () => ({
  useCommentTriggerPreview: () => ({ agents: [], blocked: [] }),
}));

vi.mock("../../editor", async () => ({
  ...(await vi.importActual<typeof import("../../editor/use-upload-gate")>("../../editor/use-upload-gate")),
  ...(await vi.importActual<typeof import("../../editor/use-lazy-editor")>("../../editor/use-lazy-editor")),
  ...(await vi.importActual<typeof import("../../editor/use-composer-submit")>("../../editor/use-composer-submit")),
  useEditorUpload: () => ({ uploadWithToast: vi.fn(), upload: vi.fn(), uploading: false }),
  useFileDropZone: () => ({ isDragOver: false, dropZoneProps: {} }),
  FileDropOverlay: () => null,
  ReadonlyContent: ({ content }: { content: string }) => <div>{content}</div>,
  Attachment: () => null,
  AttachmentDownloadProvider: ({ children }: { children: ReactNode }) => <>{children}</>,
  ContentEditor: forwardRef(function MockContentEditor() {
    return <textarea data-testid="editor" />;
  }),
}));

import { CommentCard } from "./comment-card";

function mirrored(extra: Partial<TimelineEntry>): TimelineEntry {
  return {
    type: "comment",
    id: "c-1",
    actor_type: "system",
    actor_id: "00000000-0000-0000-0000-000000000000",
    content: "Does this include saved searches?",
    parent_id: null,
    comment_type: "comment",
    reactions: [],
    attachments: [],
    created_at: "2026-09-11T07:00:00Z",
    updated_at: "2026-09-11T07:00:00Z",
    revision: 1,
    actor_source: "github",
    actor_source_label: "review_comment river-7 https://github.com/acme/api/pull/91#discussion_r11",
    ...extra,
  };
}

function renderRoot(entry: TimelineEntry) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return renderWithI18n(
    <QueryClientProvider client={qc}>
      <CommentCard
        issueId="issue-1"
        entry={entry}
        replies={[]}
        currentUserId="user-1"
        onReply={vi.fn().mockResolvedValue(true)}
        onEdit={vi.fn().mockResolvedValue(undefined)}
        onDelete={vi.fn()}
        onToggleReaction={vi.fn()}
      />
    </QueryClientProvider>,
  );
}

describe("CommentCard — linked GitHub feedback", () => {
  it("names an unlinked author by login everywhere, never as System", () => {
    renderRoot(mirrored({}));
    expect(screen.getByRole("link", { name: "@river-7" })).toHaveAttribute("href", "https://github.com/river-7");
    expect(screen.getByText("External")).toBeTruthy();
    expect(screen.getByText("Review comment")).toBeTruthy();
    expect(screen.getByRole("group", { name: "Comment by @river-7" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "GitHub · api #91" })).toHaveAttribute(
      "href",
      "https://github.com/acme/api/pull/91#discussion_r11",
    );
  });

  it("shows a linked member by name with their GitHub login", () => {
    renderRoot(mirrored({
      actor_type: "member",
      actor_id: "user-2",
      actor_source_label: "approved sol-p https://github.com/acme/web/pull/218#pullrequestreview-10",
    }));
    expect(screen.getByRole("link", { name: "@sol-p" })).toHaveAttribute("href", "https://github.com/sol-p");
    expect(screen.getByText("Approved")).toBeTruthy();
    expect(screen.getByRole("group", { name: "Comment by Ada" })).toBeTruthy();
    expect(screen.queryByText("External")).toBeNull();
  });

  it("renders a malformed source URL as an ordinary comment instead of throwing", () => {
    const { container } = renderRoot(mirrored({ actor_source_label: "review_comment river-7 https://github.com:abc/acme/api/pull/91#discussion_r11" }));
    expect(screen.getByText("Does this include saved searches?")).toBeTruthy();
    expect(container.querySelector('[data-slot="comment-github-feedback"]')).toBeNull();
  });

  it.each([
    ["linked", { actor_type: "member", actor_id: "user-2" }, "Ada"],
    ["External", {}, "@river-7"],
  ] as const)("keeps %s source metadata on the author row, not in the body", (_, extra, author) => {
    const { container } = renderRoot(mirrored(extra));
    const slot = container.querySelector('[data-slot="comment-github-feedback"]')!;
    expect(slot.closest('[id^="root-comment-body-"]')).toBeNull();
    expect(slot.parentElement).toContainElement(screen.getByText(author));
    expect(slot.parentElement).toContainElement(screen.getByText("Review comment"));
  });
});
