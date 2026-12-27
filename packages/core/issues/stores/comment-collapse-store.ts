import { create } from "zustand";
import { createJSONStorage, persist } from "zustand/middleware";
import { createWorkspaceAwareStorage, registerForWorkspaceRehydration } from "../../platform/workspace-storage";
import { defaultStorage } from "../../platform/storage";

/** Explicit false preserves a manual expansion across changes to the default. */
type Overrides = Record<string, Record<string, boolean>>;
interface CommentCollapseStore {
  overridesByIssue: Overrides;
  defaultsByIssue: Record<string, string[]>;
  setDefaults: (issueId: string, ids: string[]) => void;
  isCollapsed: (issueId: string, commentId: string) => boolean;
  toggle: (issueId: string, commentId: string) => void;
  collapseAll: (issueId: string, commentIds: readonly string[]) => void;
  expandAll: (issueId: string) => void;
}

export const useCommentCollapseStore = create<CommentCollapseStore>()(
  persist((set, get) => {
    const override = (issueId: string, choices: Record<string, boolean>) =>
      set((s) => ({ overridesByIssue: { ...s.overridesByIssue, [issueId]: choices } }));
    return {
      overridesByIssue: {}, defaultsByIssue: {},
      setDefaults: (issueId, ids) => set((s) => ({ defaultsByIssue: { ...s.defaultsByIssue, [issueId]: ids } })),
      isCollapsed: (issueId, commentId) => get().overridesByIssue[issueId]?.[commentId] ??
        get().defaultsByIssue[issueId]?.includes(commentId) ?? false,
      toggle: (issueId, commentId) => override(issueId, {
        ...get().overridesByIssue[issueId], [commentId]: !get().isCollapsed(issueId, commentId),
      }),
      collapseAll: (issueId, ids) => override(issueId, Object.fromEntries(ids.map((id) => [id, true]))),
      expandAll: (issueId) => override(issueId, Object.fromEntries([
        ...Object.keys(get().overridesByIssue[issueId] ?? {}), ...(get().defaultsByIssue[issueId] ?? []),
      ].map((id) => [id, false]))),
    };
  }, {
    name: "multica_comment_collapse",
    storage: createJSONStorage(() => createWorkspaceAwareStorage(defaultStorage)),
    partialize: ({ overridesByIssue }) => ({ overridesByIssue }),
    merge: (persisted, current) => {
      const saved = persisted as { overridesByIssue?: Overrides; collapsedByIssue?: Record<string, string[]> } | undefined;
      return { ...current, overridesByIssue: saved?.overridesByIssue ?? Object.fromEntries(
        Object.entries(saved?.collapsedByIssue ?? {}).map(([issueId, ids]) => [issueId, Object.fromEntries(ids.map((id) => [id, true]))]),
      ) };
    },
  }),
);
registerForWorkspaceRehydration(() => useCommentCollapseStore.persist.rehydrate());
