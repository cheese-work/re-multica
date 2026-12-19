/**
 * Simulated thread render benchmark (opt-in, MULTICA_PERF_GUARD=1). Renders the
 * real CommentCard and Markdown renderer for a thread of 10 and 1,000 replies,
 * each mentioning a member and an issue. A thread that renders every reply body
 * fails at 1,000 replies; mounted replies must show their mention chips. Wall
 * time and Profiler durations go to MULTICA_PERF_REPORT_DIR/thread-report.json.
 */
import { createHash } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { Profiler, type ProfilerOnRenderCallback } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup } from "@testing-library/react";
import { forwardRef, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { TimelineEntry } from "@multica/core/types";
import { renderWithI18n } from "../../test/i18n";

vi.mock("@multica/core/api", () => ({
  api: { uploadFile: vi.fn() },
  dispatchReasonCode: () => undefined,
  errorCode: () => undefined,
}));

vi.mock("../../navigation", () => ({
  useNavigation: () => ({
    push: vi.fn(),
    openInNewTab: vi.fn(),
    pathname: "/acme/issues",
    getShareableUrl: (p: string) => `https://app.example${p}`,
  }),
  useOptionalNavigation: () => ({ push: vi.fn(), openInNewTab: vi.fn() }),
  resolveClickIntent: () => "push",
  useAppOrigin: () => null,
}));

// The composer asks whether the viewer is a guest (MUL-9420); these tests
// render as a member without an auth store.
vi.mock("@multica/core/permissions", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/permissions")>()),
  useIsGuest: () => false,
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

// The real Markdown renderer stays in, so mention chips are what a reader sees.
vi.mock("../../editor", async () => ({
  ...(await vi.importActual<typeof import("../../editor/use-upload-gate")>("../../editor/use-upload-gate")),
  ...(await vi.importActual<typeof import("../../editor/use-lazy-editor")>("../../editor/use-lazy-editor")),
  ...(await vi.importActual<typeof import("../../editor/use-composer-submit")>("../../editor/use-composer-submit")),
  ...(await vi.importActual<typeof import("../../editor/readonly-content")>("../../editor/readonly-content")),
  useEditorUpload: () => ({ uploadWithToast: vi.fn(), upload: vi.fn(), uploading: false }),
  useFileDropZone: () => ({ isDragOver: false, dropZoneProps: {} }),
  FileDropOverlay: () => null,
  Attachment: () => null,
  AttachmentDownloadProvider: ({ children }: { children: ReactNode }) => <>{children}</>,
  ContentEditor: forwardRef(function MockContentEditor() {
    return <textarea data-testid="editor" />;
  }),
}));

vi.mock("@multica/core/paths", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/paths")>()),
  useWorkspacePaths: () => ({ issueDetail: (id: string) => `/acme/issues/${id}` }),
  useWorkspaceSlug: () => "acme",
}));

vi.mock("./issue-mention-card", () => ({
  IssueMentionCard: ({ issueId, fallbackLabel }: { issueId: string; fallbackLabel?: string }) => (
    <span data-testid="issue-mention-card">{fallbackLabel ?? issueId}</span>
  ),
}));

vi.mock("../../editor/link-hover-card", () => ({
  useLinkHover: () => ({}),
  LinkHoverCard: () => null,
}));

import { CommentCard } from "./comment-card";

import { resetRememberedThreadRowHeights } from "./virtual-thread-row";

const SAMPLES = 5;

function reply(n: number): TimelineEntry {
  return {
    type: "comment",
    id: `reply-${n}`,
    actor_type: "member",
    actor_id: "user-2",
    content: `Reply ${n} [@Ada](mention://member/user-1) see [PF-1](mention://issue/issue-1)`,
    parent_id: n === 0 ? null : "root",
    comment_type: "comment",
    reactions: [],
    attachments: [],
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    revision: 1,
  };
}

let observers: { callback: IntersectionObserverCallback; node?: Element }[] = [];

/** Reports the one observed row whose id is given as in view. */
function intersect(id: string) {
  act(() => {
    for (const { callback, node } of observers) {
      if (node?.id === id || node?.querySelector(`#${id}`)) {
        callback([{ target: node, isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);
      }
    }
  });
}

/** Reply bodies a reader can see, checked for their text and both mentions. */
function renderedReplies(container: HTMLElement) {
  const bodies = Array.from(container.querySelectorAll('[data-mc="comment-reply"] [data-rich-content]'));
  for (const body of bodies) {
    expect(body.textContent).toMatch(/^Reply \d+ @Ada see PF-1$/);
    expect(body.querySelector(".mention")?.textContent).toBe("@Ada");
    expect(body.querySelector('[data-testid="issue-mention-card"]')?.textContent).toBe("PF-1");
  }
  return bodies.length;
}

function seedReplies(count: number): TimelineEntry[] {
  return Array.from({ length: count }, (_, i) => reply(i + 1));
}

async function renderThread(count: number) {
  // Observers belong to one render; a previous sample's are gone with its tree.
  observers = [];
  const replies = seedReplies(count);
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let commits = 0;
  let renderMs = 0;
  const onRender: ProfilerOnRenderCallback = (_id, _phase, actual) => {
    commits++;
    renderMs += actual;
  };
  const start = performance.now();
  let container!: HTMLElement;
  await act(async () => {
    ({ container } = renderWithI18n(
      <Profiler id="thread" onRender={onRender}>
        <QueryClientProvider client={qc}>
          <CommentCard
            issueId="issue-1"
            replyScrollParent={document.body}
            entry={{ ...reply(0), id: "root" }}
            replies={replies}
            currentUserId="user-1"
            onReply={vi.fn().mockResolvedValue(true)}
            onEdit={vi.fn().mockResolvedValue(undefined)}
            onDelete={vi.fn()}
            onToggleReaction={vi.fn()}
            onCopyLink={vi.fn()}
            onCreateSubIssue={vi.fn()}
          />
        </QueryClientProvider>
      </Profiler>,
    ));
  });
  const wallMs = performance.now() - start;
  const anchors = replies.filter((r) => container.querySelector(`#comment-${r.id}`)).length;
  const mounted = renderedReplies(container);
  // A reply scrolled into view renders with its mentions.
  const last = `comment-reply-${count}`;
  intersect(last);
  const lastShown = container.querySelector(`#${last} [data-rich-content]`)?.textContent ?? "";
  renderedReplies(container);
  cleanup();
  qc.clear();
  resetRememberedThreadRowHeights();
  return { anchors, mounted, lastShown, commits, renderMs, wallMs };
}

interface ThreadRun {
  items: number;
  /** Reply bodies rendered before any scroll; zero is expected when virtualized. */
  mounted: number;
  /** Replies that keep their link anchor. */
  anchors: number;
  /** The last reply, scrolled into view, rendered with both mention chips. */
  lastShown: boolean;
  commits: number;
  commitSamples: number[];
  wallMs: number[];
  renderMs: number[];
}

describe.skipIf(!process.env.MULTICA_PERF_GUARD)("Thread render benchmark", () => {
  beforeEach(() => {
    observers = [];
    vi.stubGlobal("IntersectionObserver", class {
      entry: { callback: IntersectionObserverCallback; node?: Element };
      constructor(callback: IntersectionObserverCallback) {
        this.entry = { callback };
        observers.push(this.entry);
      }
      observe(node: Element) {
        this.entry.node = node;
      }
      unobserve() {}
      disconnect() {
        observers = observers.filter((entry) => entry !== this.entry);
      }
    });
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("renders a bounded set of replies, with their mentions, at 1,000 replies", async () => {
    const runs: ThreadRun[] = [];
    for (const count of [10, 1000]) {
      const run: ThreadRun = { items: count, mounted: 0, anchors: 0, lastShown: false, commits: 0, commitSamples: [], wallMs: [], renderMs: [] };
      // The first render pays module and i18n warmup; it is not a sample. It
      // already fails a large view that mounts everything, before the slow
      // samples run.
      const first = await renderThread(count);
      if (count > 10) expect(first.mounted, `mounted replies at ${count}`).toBeLessThanOrEqual(30);
      for (let i = 0; i < SAMPLES; i++) {
        const sample = await renderThread(count);
        expect(sample.anchors, "every reply keeps its anchor").toBe(count);
        expect(sample.lastShown).toBe(`Reply ${count} @Ada see PF-1`);
        run.anchors = sample.anchors;
        run.lastShown = true;
        if (i > 0) expect(sample.mounted, "mounted replies vary between identical renders").toBe(run.mounted);
        run.mounted = sample.mounted;
        run.commits = Math.max(run.commits, sample.commits);
        run.commitSamples.push(sample.commits);
        run.wallMs.push(sample.wallMs);
        run.renderMs.push(sample.renderMs);
      }
      runs.push(run);
    }
    const [small, large] = runs as [ThreadRun, ThreadRun];

    const dir = process.env.MULTICA_PERF_REPORT_DIR;
    if (dir) {
      mkdirSync(dir, { recursive: true });
      // The digest covers the root and every seeded reply, so two reports can
      // prove they rendered identical threads.
      const fixture = { items: runs.map((r) => r.items) };
      const fixtureDigest = createHash("sha256")
        .update(JSON.stringify({ fixture, root: reply(0), replies: runs.map((r) => seedReplies(r.items)) }))
        .digest("hex");
      writeFileSync(
        join(dir, "thread-report.json"),
        JSON.stringify({ samples: SAMPLES, fixture, fixture_digest: fixtureDigest, runs }, null, 2),
      );
    }
    console.info(
      `thread: replies ${small.mounted} -> ${large.mounted}, commits ${small.commitSamples} -> ${large.commitSamples}`,
    );

    // A short thread shows every reply.
    expect(small.mounted).toBe(10);
    // A long thread renders reply bodies on demand, never all of them.
    expect(large.mounted).toBeLessThanOrEqual(30);
    // The virtualized path costs a few fixed commits; one per reply would add
    // hundreds.
    expect(large.commits).toBeLessThanOrEqual(small.commits + 5);
  }, 120_000);
});
