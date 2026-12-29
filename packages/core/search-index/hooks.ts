import { useEffect } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { WSClient } from "../api/ws-client";
import type { MemberUpdatedPayload, WSEventType } from "../types";
import { workspaceKeys, workspaceListOptions } from "../workspace/queries";
import { getLocalSearchIndex } from "./instance";

/** Server events after which the local copy is likely behind. */
const SEARCH_INDEX_EVENTS: WSEventType[] = [
  "issue:created",
  "issue:updated",
  "issue:deleted",
  "issue_metadata:changed",
  "issue_properties:changed",
  "comment:created",
  "comment:updated",
  "comment:deleted",
  "project:created",
  "project:updated",
  "project:deleted",
  "project:members_changed",
  "project:access_revoked",
];

/**
 * Keeps the local search index attached to the workspace this tab shows and
 * nudges it to catch up after realtime events, reconnects, and returning to
 * the tab. The worker also catches up on its own: every few minutes, or every
 * half hour while the realtime connection is up.
 */
export function useLocalSearchIndexSync(
  wsClient: WSClient | null,
  userId: string | null,
  workspaceId: string | null,
  workspaceSlug: string | null,
  isGuest: boolean,
): void {
  const { data: workspaces } = useQuery({ ...workspaceListOptions(), enabled: !!userId });
  const queryClient = useQueryClient();
  const workspace = workspaces?.find((item) => item.id === workspaceId);
  const issuePrefix = workspace?.issue_prefix;
  const localSearchAllowed = !isGuest && workspace !== undefined && workspace.action_access?.bulk_export !== false;

  useEffect(() => {
    if (!userId || !workspaceId || !workspaceSlug || !localSearchAllowed) return;
    const index = getLocalSearchIndex();
    index.attach({ userId, workspaceId, workspaceSlug, issuePrefix });
    return () => index.detach();
  }, [userId, workspaceId, workspaceSlug, issuePrefix, localSearchAllowed]);

  // The workspace list also reflects access changes that happened offline.
  useEffect(() => {
    if (!userId || !workspaces) return;
    void getLocalSearchIndex().prune(
      userId,
      workspaces.filter((item) => item.action_access?.bulk_export !== false).map((item) => item.id),
    );
  }, [userId, workspaces]);

  useEffect(() => {
    if (!wsClient) return;
    const poke = () => getLocalSearchIndex().poke();
    const unsubscribes = SEARCH_INDEX_EVENTS.map((event) => wsClient.on(event, poke));
    unsubscribes.push(
      wsClient.onReconnect(poke),
      // No other event reports a change to this user's own access. When the
      // server closes the socket instead (a demotion to guest), the worker is
      // back to polling every few minutes.
      wsClient.on("member:updated", (payload) => {
        const { member } = payload as MemberUpdatedPayload;
        if (member?.user_id === userId) {
          void queryClient.invalidateQueries({ queryKey: workspaceKeys.list() });
          getLocalSearchIndex().poke({ now: true });
        }
      }),
    );
    return () => unsubscribes.forEach((unsubscribe) => unsubscribe());
  }, [wsClient, userId, queryClient]);

  useEffect(() => {
    if (typeof document === "undefined") return;
    const report = () =>
      getLocalSearchIndex().setPageState({
        visible: document.visibilityState === "visible",
        live: wsClient?.getStatus() === "connected",
      });
    const onVisibilityChange = () => {
      report();
      if (document.visibilityState === "visible") getLocalSearchIndex().poke({ now: true });
    };
    report();
    document.addEventListener("visibilitychange", onVisibilityChange);
    const unsubscribeStatus = wsClient?.onStatusChange(report);
    return () => {
      document.removeEventListener("visibilitychange", onVisibilityChange);
      unsubscribeStatus?.();
    };
  }, [wsClient]);
}
