import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useCurrentWorkspace } from "@multica/core/paths";
import { useAuthStore } from "@multica/core/auth";
import { ConfigApprovalCard } from "./config-approval-card";

type Props = {
  conversation: "issue_id" | "chat_session_id";
  conversationId: string;
  sourceId: string;
  className?: string;
};

export function SourceApprovalCards(props: Props) {
  const workspace = useCurrentWorkspace();
  return workspace?.action_access?.view_config_approvals
    ? <WorkspaceApprovalCards {...props} workspaceId={workspace.id} />
    : null;
}

function WorkspaceApprovalCards({ conversation, conversationId, sourceId, className, workspaceId }: Props & { workspaceId: string }) {
  const userId = useAuthStore((state) => state.user?.id);
  const { data } = useQuery({
    queryKey: ["configApprovals", workspaceId, conversation, conversationId, userId],
    queryFn: () => api.configApprovals(workspaceId, conversation, conversationId),
    enabled: !!userId, staleTime: 30_000, gcTime: 0, retry: false,
  });
  const cards = data?.filter((card) => card.source_id === sourceId);
  return cards && cards.length ? <div className={className}>
    {cards.map(({ id }) => <ConfigApprovalCard key={id} workspaceId={workspaceId} proposalId={id} />)}
  </div> : null;
}
