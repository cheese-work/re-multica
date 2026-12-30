"use client";

import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useCurrentWorkspace } from "@multica/core/paths";
import { useCurrentMember } from "@multica/core/permissions";
import { ConfigApprovalCard } from "./config-approval-card";

type Props = {
  conversation: "issue_id" | "chat_session_id";
  conversationId: string;
  sourceId: string;
  className?: string;
};

export function SourceApprovalCards(props: Props) {
  const workspace = useCurrentWorkspace();
  return workspace && <WorkspaceApprovalCards {...props} workspaceId={workspace.id} />;
}

function WorkspaceApprovalCards({ conversation, conversationId, sourceId, className, workspaceId }: Props & { workspaceId: string }) {
  const { role, userId } = useCurrentMember(workspaceId);
  const { data } = useQuery({
    queryKey: ["configApprovals", workspaceId, conversation, conversationId, userId],
    queryFn: () => api.configApprovals(workspaceId, conversation, conversationId),
    enabled: role === "owner" && !!userId, gcTime: 0, retry: false,
  });
  const cards = role === "owner" && data?.filter((card) => card.source_id === sourceId);
  return cards && cards.length ? <div className={className}>
    {cards.map(({ id }) => <ConfigApprovalCard key={id} workspaceId={workspaceId} proposalId={id} />)}
  </div> : null;
}
