/**
 * @vitest-environment jsdom
 *
 * Simulated board render benchmark (opt-in, MULTICA_PERF_GUARD=1). Renders the
 * real BoardView with 10 and 1,000 synthetic issues and compares what does not
 * depend on the machine: mounted cards and React commits. A board that mounts
 * every card, or commits once per issue, fails at 1,000 issues. Wall time and
 * Profiler durations go to MULTICA_PERF_REPORT_DIR/board-report.json.
 */
import { createHash } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { Profiler, type ProfilerOnRenderCallback } from "react";
import { act } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ViewStoreProvider } from "@multica/core/issues/stores/view-store-context";
import { getIssueSurfaceViewStore } from "@multica/core/issues/stores/surface-view-store";
import type { Issue, IssueStatus } from "@multica/core/types";
import { renderWithI18n } from "../../test/i18n";
import { IssueContextMenuProvider } from "../actions/issue-actions-context-menu";
import { BoardView } from "./board-view";
import { ScrollRestorationProvider } from "../../platform";

// jsdom has no layout, so dnd-kit never reports a hovered column by itself.
const drag = vi.hoisted(() => ({ isOver: false }));
vi.mock("@dnd-kit/core", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@dnd-kit/core")>();
  return {
    ...actual,
    useDroppable: (args: Parameters<typeof actual.useDroppable>[0]) => ({
      ...actual.useDroppable(args),
      isOver: drag.isOver,
    }),
  };
});

vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));

vi.mock("@multica/core/properties", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/properties")>()),
  propertyListOptions: () => ({
    queryKey: ["properties"],
    queryFn: async () => [],
  }),
  useSetIssueProperty: () => ({ mutate: () => {} }),
  useUnsetIssueProperty: () => ({ mutate: () => {} }),
}));

vi.mock("@multica/core/workspace/hooks", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/workspace/hooks")>()),
  useActorName: () => ({ getActorName: () => "Someone" }),
}));

vi.mock("@multica/core/auth", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/auth")>()),
  useAuthStore: (selector: (state: { user: { id: string } }) => unknown) =>
    selector({ user: { id: "viewer-1" } }),
}));

vi.mock("@multica/core/agents", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/agents")>()),
  isAgentRuntimeBound: () => true,
  useAgentPresenceDetail: () => ({ availability: "offline", workload: null }),
}));

vi.mock("@multica/core/paths", async (importOriginal) => {
  const actual =
    await importOriginal<typeof import("@multica/core/paths")>();
  return {
    ...actual,
    useCurrentWorkspace: () => ({ id: "ws-1", slug: "acme" }),
    useWorkspacePaths: () => actual.paths.workspace("acme"),
  };
});

vi.mock("../../navigation", () => ({
  AppLink: ({ children, ...props }: React.ComponentProps<"a">) => (
    <a {...props}>{children}</a>
  ),
  useNavigation: () => ({
    push: () => {},
    openInNewTab: () => {},
    getShareableUrl: (path: string) => `https://app.example${path}`,
    pathname: "/",
  }),
  resolveClickIntent: () => "push",
  useIntentNavigate: () => () => {},
}));

const STATUSES: IssueStatus[] = ["backlog", "todo", "in_progress"];
const SAMPLES = 5;

function makeIssue(n: number): Issue {
  const at = new Date(Date.UTC(2026, 0, 1, 0, n)).toISOString();
  return {
    id: `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`,
    workspace_id: "ws-1",
    number: n,
    identifier: `PF-${n}`,
    title: `Perf issue ${n}`,
    description: null,
    status: STATUSES[n % 3]!,
    priority: "none",
    assignee_type: null,
    assignee_id: null,
    creator_type: "member",
    creator_id: "member-1",
    parent_issue_id: null,
    project_id: null,
    position: n,
    stage: null,
    start_date: null,
    due_date: null,
    labels: [],
    metadata: {},
    properties: {},
    created_at: at,
    updated_at: at,
  };
}

class ObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

interface BoardRun {
  items: number;
  mounted: number;
  /** Mounted cards that are distinct seeded issues. */
  distinct: number;
  /** Mounted cards per column, in column order. */
  columns: number[];
  /** Most commits seen in one sample; query timing moves it by one or two. */
  commits: number;
  commitSamples: number[];
  wallMs: number[];
  renderMs: number[];
}

function seedIssues(count: number): Issue[] {
  return Array.from({ length: count }, (_, i) => makeIssue(i + 1));
}

async function renderBoard(count: number) {
  const issues = seedIssues(count);
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  const store = getIssueSurfaceViewStore(`board-perf-${count}-${Math.random()}`);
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
      <Profiler id="board" onRender={onRender}>
        <QueryClientProvider client={queryClient}>
          <ViewStoreProvider store={store}>
            <ScrollRestorationProvider adapter={{ get: () => undefined }}>
              <IssueContextMenuProvider>
                <BoardView issues={issues} visibleStatuses={STATUSES} onMoveIssue={() => {}} />
              </IssueContextMenuProvider>
            </ScrollRestorationProvider>
          </ViewStoreProvider>
        </QueryClientProvider>
      </Profiler>,
    ));
  });
  // Let query results and layout effects settle so every sample counts the
  // same commits.
  for (let i = 0; i < 3; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
  }
  const wallMs = performance.now() - start;
  const mountedCards = container.querySelectorAll("[data-board-card]").length;
  // Each mounted card must be a different seeded issue, in a column of its own
  // status, and no column may be blank.
  const seen = new Set<number>();
  const columns = Array.from(container.querySelectorAll('[data-mc="board-column"]'), (column) => {
    const statuses = new Set<IssueStatus>();
    const cards = column.querySelectorAll("[data-board-card]");
    for (const card of cards) {
      const n = Number(card.textContent?.match(/Perf issue (\d+)/)?.[1]);
      if (n >= 1 && n <= count) {
        seen.add(n);
        statuses.add(STATUSES[n % 3]!);
      }
    }
    return { cards: cards.length, statuses: statuses.size };
  });
  cleanup();
  queryClient.clear();
  return {
    mountedCards,
    distinctCards: seen.size,
    columns: columns.map((c) => c.cards),
    oneStatusPerColumn: columns.every((c) => c.statuses === 1),
    commits,
    renderMs,
    wallMs,
  };
}

/**
 * A faster board that shows fewer issues is not faster. Every status column
 * shows cards of its own status, each card is a different seeded issue, and a
 * large board stays within its virtualization window.
 */
function expectVisibleBoard(sample: Awaited<ReturnType<typeof renderBoard>>, count: number) {
  expect(sample.columns, `cards per column at ${count}`).toHaveLength(STATUSES.length);
  for (const cards of sample.columns) expect(cards, `blank column at ${count}`).toBeGreaterThan(0);
  expect(sample.oneStatusPerColumn, `cards in the wrong column at ${count}`).toBe(true);
  expect(sample.distinctCards, `distinct seeded cards at ${count}`).toBe(sample.mountedCards);
  if (count > 10) expect(sample.mountedCards, `mounted cards at ${count}`).toBeLessThanOrEqual(STATUSES.length * 30);
}

describe.skipIf(!process.env.MULTICA_PERF_GUARD)("Board render benchmark", () => {
  beforeEach(() => {
    vi.stubGlobal("IntersectionObserver", ObserverStub);
    vi.stubGlobal("ResizeObserver", ObserverStub);
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("mounts and commits the same at 1,000 issues as at 10", async () => {
    const runs: BoardRun[] = [];
    for (const count of [10, 1000]) {
      const run: BoardRun = { items: count, mounted: 0, distinct: 0, columns: [], commits: 0, commitSamples: [], wallMs: [], renderMs: [] };
      // The first render pays module and i18n warmup; it is not a sample. It
      // already fails a large view that mounts everything, before the slow
      // samples run.
      const first = await renderBoard(count);
      expectVisibleBoard(first, count);
      for (let i = 0; i < SAMPLES; i++) {
        const sample = await renderBoard(count);
        expectVisibleBoard(sample, count);
        if (i > 0) {
          expect(sample.mountedCards, "mounted cards vary between identical renders").toBe(run.mounted);
        }
        run.mounted = sample.mountedCards;
        run.distinct = sample.distinctCards;
        run.columns = sample.columns;
        run.commits = Math.max(run.commits, sample.commits);
        run.commitSamples.push(sample.commits);
        run.wallMs.push(sample.wallMs);
        run.renderMs.push(sample.renderMs);
      }
      runs.push(run);
    }
    const [small, large] = runs as [BoardRun, BoardRun];

    const dir = process.env.MULTICA_PERF_REPORT_DIR;
    if (dir) {
      mkdirSync(dir, { recursive: true });
      // The digest covers every seeded issue, so two reports can prove they
      // rendered identical boards.
      const fixture = { items: runs.map((r) => r.items), statuses: STATUSES };
      const fixtureDigest = createHash("sha256")
        .update(JSON.stringify({ fixture, issues: runs.map((r) => seedIssues(r.items)) }))
        .digest("hex");
      writeFileSync(
        join(dir, "board-report.json"),
        JSON.stringify({ samples: SAMPLES, fixture, fixture_digest: fixtureDigest, runs }, null, 2),
      );
    }
    console.info(
      `board: cards ${small.mounted} -> ${large.mounted}, commits ${small.commitSamples} -> ${large.commitSamples}`,
    );

    // Every card of a small board is on screen.
    expect(small.mounted).toBe(10);
    // A large board mounts a bounded window per column, never every card.
    expect(large.mounted).toBeLessThanOrEqual(STATUSES.length * 30);
    // The virtualized path costs a few fixed commits; one per issue would add
    // hundreds.
    expect(large.commits).toBeLessThanOrEqual(small.commits + 5);
  }, 120_000);
});
