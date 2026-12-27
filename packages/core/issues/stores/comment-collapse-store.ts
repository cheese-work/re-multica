import { create } from "zustand";
import { createJSONStorage, persist } from "zustand/middleware";
import { createWorkspaceAwareStorage, registerForWorkspaceRehydration } from "../../platform/workspace-storage";
import { defaultStorage } from "../../platform/storage";

type IdsByIssue = Record<string, string[]>;
interface CommentCollapseStore {
  collapsedByIssue: IdsByIssue;
  expandedByIssue: IdsByIssue;
  defaultsByIssue: IdsByIssue;
  setDefaults: (issueId: string, ids: string[]) => void;
  isCollapsed: (issueId: string, commentId: string) => boolean;
  toggle: (issueId: string, commentId: string) => void;
  collapseAll: (issueId: string, commentIds: readonly string[]) => void;
  expandAll: (issueId: string) => void;
}

function withIds(byIssue: IdsByIssue, issueId: string, ids: readonly string[]): IdsByIssue {
  if (ids.length) return { ...byIssue, [issueId]: [...new Set(ids)] };
  if (!(issueId in byIssue)) return byIssue;
  const { [issueId]: _, ...rest } = byIssue;
  return rest;
}

export const useCommentCollapseStore = create<CommentCollapseStore>()(
  persist(
    (set, get) => ({
      collapsedByIssue: {}, expandedByIssue: {}, defaultsByIssue: {},
      setDefaults: (issueId, ids) => set((s) => ({ defaultsByIssue: withIds(s.defaultsByIssue, issueId, ids) })),
      isCollapsed: (issueId, commentId) => {
        const s = get();
        return s.collapsedByIssue[issueId]?.includes(commentId) ||
          (!s.expandedByIssue[issueId]?.includes(commentId) && !!s.defaultsByIssue[issueId]?.includes(commentId));
      },
      toggle: (issueId, commentId) => {
        const collapsed = !get().isCollapsed(issueId, commentId);
        set((s) => ({
          collapsedByIssue: withIds(s.collapsedByIssue, issueId, collapsed
            ? [...(s.collapsedByIssue[issueId] ?? []), commentId]
            : (s.collapsedByIssue[issueId] ?? []).filter((id) => id !== commentId)),
          expandedByIssue: withIds(s.expandedByIssue, issueId, collapsed
            ? (s.expandedByIssue[issueId] ?? []).filter((id) => id !== commentId)
            : [...(s.expandedByIssue[issueId] ?? []), commentId]),
        }));
      },
      collapseAll: (issueId, ids) => set((s) => ({
        collapsedByIssue: withIds(s.collapsedByIssue, issueId, ids),
        expandedByIssue: withIds(s.expandedByIssue, issueId, []),
      })),
      expandAll: (issueId) => set((s) => ({
        collapsedByIssue: withIds(s.collapsedByIssue, issueId, []),
        expandedByIssue: withIds(s.expandedByIssue, issueId, [
          ...(s.expandedByIssue[issueId] ?? []),
          ...(s.collapsedByIssue[issueId] ?? []),
          ...(s.defaultsByIssue[issueId] ?? []),
        ]),
      })),
    }),
    {
      name: "multica_comment_collapse",
      storage: createJSONStorage(() => createWorkspaceAwareStorage(defaultStorage)),
      partialize: ({ collapsedByIssue, expandedByIssue }) => ({ collapsedByIssue, expandedByIssue }),
    },
  ),
);

registerForWorkspaceRehydration(() => useCommentCollapseStore.persist.rehydrate());
