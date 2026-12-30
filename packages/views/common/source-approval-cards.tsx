"use client";

import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useAuthStore } from "@multica/core/auth";
import { useCurrentWorkspace, useWorkspacePaths } from "@multica/core/paths";
import { ConfigApprovalCard } from "./config-approval-card";

type Props = {
  className?: string;
  conversation: "issue_id" | "chat_session_id";
  conversationId: string;
  sourceId: string;
  onRequestAgain?: (prompt: string, agentId: string) => Promise<unknown>;
};

export function SourceApprovalCards(props: Props) {
  const workspaceId = useCurrentWorkspace()?.id;
  const userId = useAuthStore((s) => s.user?.id);
  if (!workspaceId || !userId) return null;
  return <OwnerCards {...props} workspaceId={workspaceId} userId={userId} />;
}

function OwnerCards({ className, conversation, conversationId, sourceId, onRequestAgain, workspaceId, userId }:
  Props & { workspaceId: string; userId: string }) {
  const paths = useWorkspacePaths();
  const { data: approvals, isError } = useQuery({
    queryKey: ["configApprovals", workspaceId, conversation, conversationId, userId],
    queryFn: () => api.configApprovals(workspaceId, conversation, conversationId),
    staleTime: 0,
    gcTime: 0,
    retry: false,
  });
  if (isError) return null;
  const matching = approvals?.filter((approval) => approval.source_id === sourceId);
  if (!matching?.length) return null;
  return <div className={className}>{matching.map((approval) => (
    <ConfigApprovalCard
      key={approval.id}
      workspaceId={workspaceId}
      proposalId={approval.id}
      passkeySettingsHref={`${paths.settings()}?tab=profile&section=two-step-verification`}
      onRequestAgain={onRequestAgain && (() => onRequestAgain(
        "Please file a fresh configuration approval for the same change. Keep the proposed values inside the approval card.",
        approval.requester_agent_id,
      ))}
    />
  ))}</div>;
}
