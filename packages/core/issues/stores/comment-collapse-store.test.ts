// @vitest-environment jsdom
import { beforeAll, beforeEach, describe, expect, it } from "vitest";
import { useCommentCollapseStore } from "./comment-collapse-store";
import { setCurrentWorkspace } from "../../platform/workspace-storage";

// Node 25 ships a partial `localStorage` shim under jsdom that's missing
// `clear`/`removeItem`; replace it with a real in-memory Storage so persist
// can round-trip values.
beforeAll(() => {
  if (typeof globalThis.localStorage?.setItem !== "function") {
    const values = new Map<string, string>();
    const storage: Storage = {
      get length() { return values.size; },
      clear: () => values.clear(),
      getItem: (k) => values.get(k) ?? null,
      key: (i) => Array.from(values.keys())[i] ?? null,
      removeItem: (k) => { values.delete(k); },
      setItem: (k, v) => { values.set(k, v); },
    };
    Object.defineProperty(globalThis, "localStorage", { configurable: true, value: storage });
    Object.defineProperty(window, "localStorage", { configurable: true, value: storage });
  }
});

describe("comment collapse store", () => {
  beforeEach(() => {
    useCommentCollapseStore.setState({ overridesByIssue: {}, defaultsByIssue: {} });
  });

  it("toggle collapses and expands a single comment", () => {
    const { toggle } = useCommentCollapseStore.getState();

    toggle("issue-1", "c1");
    expect(useCommentCollapseStore.getState().isCollapsed("issue-1", "c1")).toBe(true);
    expect(useCommentCollapseStore.getState().isCollapsed("issue-1", "c2")).toBe(false);

    toggle("issue-1", "c1");
    expect(useCommentCollapseStore.getState().isCollapsed("issue-1", "c1")).toBe(false);
    expect(useCommentCollapseStore.getState().isCollapsed("issue-1", "c1")).toBe(false);
  });

  it("collapseAll replaces the issue's collapsed set and dedupes ids", () => {
    const { toggle, collapseAll } = useCommentCollapseStore.getState();
    toggle("issue-1", "stale");
    toggle("issue-2", "kept");

    collapseAll("issue-1", ["c1", "c2", "c1"]);

    const state = useCommentCollapseStore.getState();
    expect(state.isCollapsed("issue-1", "c1")).toBe(true);
    expect(state.isCollapsed("issue-1", "c2")).toBe(true);
    expect(state.isCollapsed("issue-1", "stale")).toBe(false);
    expect(state.isCollapsed("issue-2", "kept")).toBe(true);
  });

  it("collapseAll with no ids clears the issue entry", () => {
    const { collapseAll } = useCommentCollapseStore.getState();
    collapseAll("issue-1", ["c1"]);

    collapseAll("issue-1", []);
    expect(useCommentCollapseStore.getState().isCollapsed("issue-1", "c1")).toBe(false);

    collapseAll("issue-1", []);
    expect(useCommentCollapseStore.getState().isCollapsed("issue-1", "c1")).toBe(false);
  });

  it("expandAll clears one issue without touching others", () => {
    const { collapseAll, expandAll } = useCommentCollapseStore.getState();
    collapseAll("issue-1", ["c1", "c2"]);
    collapseAll("issue-2", ["c9"]);

    expandAll("issue-1");

    const state = useCommentCollapseStore.getState();
    expect(state.isCollapsed("issue-1", "c1")).toBe(false);
    expect(state.isCollapsed("issue-1", "c2")).toBe(false);
    expect(state.isCollapsed("issue-2", "c9")).toBe(true);

    expandAll("issue-1");
    expect(useCommentCollapseStore.getState().isCollapsed("issue-1", "c1")).toBe(false);
  });
});


describe("automatic thread defaults", () => {
  beforeEach(async () => {
    setCurrentWorkspace("collapse-test", "workspace-test");
    await Promise.resolve();
    useCommentCollapseStore.setState({ overridesByIssue: {}, defaultsByIssue: {} });
  });

  it("allows an explicit expansion to survive rehydration and new defaults", async () => {
    const store = useCommentCollapseStore.getState();
    store.setDefaults("issue", ["agent"]);
    expect(store.isCollapsed("issue", "agent")).toBe(true);
    store.toggle("issue", "agent");
    expect(store.isCollapsed("issue", "agent")).toBe(false);
    const persisted = await useCommentCollapseStore.persist.getOptions().storage?.getItem("multica_comment_collapse");
    expect(persisted?.state).toMatchObject({ overridesByIssue: { issue: { agent: false } } });
    expect(persisted?.state).not.toHaveProperty("defaultsByIssue");
    await useCommentCollapseStore.persist.rehydrate();
    store.setDefaults("issue", ["agent", "new"]);
    expect(store.isCollapsed("issue", "agent")).toBe(false);
    expect(store.isCollapsed("issue", "new")).toBe(true);
  });

  it("drops automatic folds when a human joins but retains manual folds", () => {
    const store = useCommentCollapseStore.getState();
    store.setDefaults("issue", ["agent"]);
    store.toggle("issue", "manual");
    store.setDefaults("issue", []);
    expect(store.isCollapsed("issue", "agent")).toBe(false);
    expect(store.isCollapsed("issue", "manual")).toBe(true);
  });

  it("unfold all overrides defaults and persists for loaded roots", () => {
    const store = useCommentCollapseStore.getState();
    store.setDefaults("issue", ["agent"]);
    store.expandAll("issue");
    expect(store.isCollapsed("issue", "agent")).toBe(false);
    store.setDefaults("issue", ["agent", "new"]);
    expect(store.isCollapsed("issue", "new")).toBe(true);
  });
});


it("reads legacy saved collapsed IDs and writes explicit choices on the next toggle", async () => {
  setCurrentWorkspace("collapse-legacy", "workspace-legacy");
  await Promise.resolve();
  localStorage.setItem("multica_comment_collapse:collapse-legacy", JSON.stringify({
    state: { collapsedByIssue: { legacy: ["saved"] } }, version: 0,
  }));
  await useCommentCollapseStore.persist.rehydrate();
  expect(useCommentCollapseStore.getState().isCollapsed("legacy", "saved")).toBe(true);
  expect(useCommentCollapseStore.getState().isCollapsed("legacy", "new")).toBe(false);
  useCommentCollapseStore.getState().toggle("legacy", "saved");
  await useCommentCollapseStore.persist.rehydrate();
  expect(useCommentCollapseStore.getState().isCollapsed("legacy", "saved")).toBe(false);
});
