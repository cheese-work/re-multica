"use client";

import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useWorkspaceId } from "@multica/core/hooks";
import { useT } from "../../i18n";

export function TaskModelSource({ taskId, open }: { taskId: string; open: boolean }) {
  const { t } = useT("settings");
  const workspaceId = useWorkspaceId();
  const { data } = useQuery({
    queryKey: ["task-model-source", workspaceId, taskId],
    queryFn: () => api.getTaskModelSource(taskId),
    enabled: open && Boolean(taskId),
    retry: false,
  });
  return data === "multica"
    ? <span className="text-caption text-muted-foreground">{t(($) => $.model_connections.run_source)}</span>
    : null;
}
