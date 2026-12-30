"use client";

import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useAuthStore } from "@multica/core/auth";
import { useCurrentWorkspace } from "@multica/core/paths";
import { ConfigApprovalCard } from "./config-approval-card";

export function SourceApprovalCards({ conversation, conversationId, sourceId, className }: {
  conversation: "issue_id" | "chat_session_id";
  conversationId: string;
  sourceId: string;
  className?: string;
}) {
  const workspaceId = useCurrentWorkspace()?.id;
  const userId = useAuthStore((state) => state.user?.id);
  const { data } = useQuery({
    queryKey: ["configApprovals", workspaceId, conversation, conversationId, userId],
    queryFn: () => api.configApprovals(workspaceId!, conversation, conversationId),
    enabled: !!workspaceId && !!userId, gcTime: 0, retry: false,
  });
  const cards = data?.filter((card) => card.source_id === sourceId);
  if (!workspaceId || !cards?.length) return null;
  return <div className={className}>
    {cards.map(({ id }) => <ConfigApprovalCard key={id} workspaceId={workspaceId} proposalId={id} />)}
  </div>;
}
