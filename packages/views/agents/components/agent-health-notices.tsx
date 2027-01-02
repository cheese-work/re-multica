"use client";

import { useMemo, type ComponentType, type ReactNode } from "react";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { modelWarning, providerFailureStreak, agentTasksOptions } from "@multica/core/agents";
import { useWorkspaceId } from "@multica/core/hooks";
import { refreshRuntimeModels, runtimeModelsOptions } from "@multica/core/runtimes";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { AlertCircle } from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { useT, useTimeAgo } from "../../i18n";
import { useBackedRuntimeName } from "./agent-runtime-place";
import { failureReasonLabel } from "./tabs/task-failure";

type NoticeProps = {
  tone?: "neutral" | "warning";
  icon: ReactNode;
  action?: ReactNode;
  children: ReactNode;
};

/**
 * Why an agent will not work although its runtime is online: a saved model the
 * runtime does not list, or newest runs that all failed at the provider.
 */
export function AgentHealthNotices({
  agent,
  runtime,
  canEdit,
  Notice,
}: {
  agent: Agent;
  runtime: AgentRuntime | null;
  canEdit: boolean;
  /** The agent page's notice row. */
  Notice: ComponentType<NoticeProps>;
}) {
  const { t } = useT("agents");
  const timeAgo = useTimeAgo();
  const wsId = useWorkspaceId();
  const queryClient = useQueryClient();

  // Same query as the work sections below, so this costs no request.
  const tasks = useInfiniteQuery(agentTasksOptions(wsId, agent.id));
  const streak = useMemo(
    () => providerFailureStreak(tasks.data?.pages.flatMap((p) => p.tasks) ?? []),
    [tasks.data],
  );

  // A Qoder agent's model lives in Qoder Cloud Agents, not on this record.
  const checkModel =
    canEdit && !!agent.model && runtime?.status === "online" && runtime.provider !== "qoder_cloud";
  const models = useQuery(runtimeModelsOptions(checkModel ? runtime.id : null));
  const warning =
    checkModel && (models.data || models.isError) && models.data?.supported !== false
      ? modelWarning(agent, runtime.provider, models.data?.models)
      : null;

  const checkedOn = useBackedRuntimeName(agent, runtime, !!warning);

  if (!streak && !warning && !agent.queue_stalled) return null;
  const icon = <AlertCircle className="size-3.5 shrink-0 text-warning" aria-hidden="true" />;

  return (
    <div className="space-y-2">
      {agent.queue_stalled && (
        <Notice tone="warning" icon={icon}>
          {runtime?.paused_at ? t(($) => $.health.queue_paused) : t(($) => $.health.queue_stalled)}
        </Notice>
      )}
      {warning && (
        <Notice
          tone={warning.kind === "unverified" ? "neutral" : "warning"}
          icon={icon}
          action={
            <Button
              variant="outline"
              size="xs"
              disabled={models.isFetching}
              onClick={() => {
                // React Query owns the error state.
                void refreshRuntimeModels(queryClient, runtime!.id).catch(() => {});
              }}
            >
              {t(($) => $.health.check_again)}
            </Button>
          }
        >
          {warning.kind === "unknown_provider"
            ? t(($) => $.health.model_unknown_provider, {
                model: agent.model,
                provider: warning.provider,
              })
            : warning.kind === "unlisted"
              ? t(($) => $.health.model_unlisted, { model: agent.model })
              : t(($) => $.health.model_unverified, { model: agent.model })}
          {checkedOn && (
            <span className="block text-muted-foreground">
              {t(($) => $.health.checked_on, { name: checkedOn })}
            </span>
          )}
        </Notice>
      )}
      {streak && (
        <Notice tone="warning" icon={icon}>
          <span className="block">
            {t(($) => $.health.runs_failing, {
              runs: streak.reachesEnd && tasks.hasNextPage ? `${streak.runs}+` : streak.runs,
              reason: failureReasonLabel(streak.reason, t),
              time: timeAgo(streak.since),
            })}
          </span>
          {streak.error && (
            <span className="mt-0.5 line-clamp-2 break-words text-muted-foreground" title={streak.error}>
              {streak.error}
            </span>
          )}
        </Notice>
      )}
    </div>
  );
}
