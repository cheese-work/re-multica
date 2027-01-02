"use client";

import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useWorkspaceId } from "@multica/core/hooks";
import { paths, useCurrentWorkspace } from "@multica/core/paths";
import { useLocale, useT } from "../../i18n";

export function TaskModelSource({ taskId, open, models, error, machine, status }: {
  taskId: string;
  open: boolean;
  models?: string[];
  error: string | null;
  machine?: string;
  status?: string;
}) {
  const { t } = useT("settings");
  const locale = useLocale();
  const workspace = useCurrentWorkspace();
  const workspaceId = useWorkspaceId();
  const { data } = useQuery({
    queryKey: ["task-model-source", workspaceId, taskId, status],
    queryFn: () => api.getTaskModelSource(taskId),
    enabled: open && Boolean(taskId),
    retry: false,
  });
  const managed = data?.source === "multica";
  const gatewayFailure = /model gateway (?:is unavailable|refused the connection|rate limit|refused the request|request failed|returned an unsupported response)/;
  const leaseFailure = /model (?:run lease (?:has ended|is unavailable)|run is busy or expired|run budget is unavailable|connection credential is unavailable)/;
  const connectionFailed = !!error && (error.startsWith("managed Claude") ||
    (managed && (gatewayFailure.test(error) || leaseFailure.test(error))));
  const spend = managed && error?.match(/workspace_model_spend_limit: spent (\d+), remaining (\d+), required (\d+) microusd/);
  const settings = useQuery({
    queryKey: ["model-connection", workspaceId],
    queryFn: () => api.getModelConnection(workspaceId),
    enabled: open && !!workspaceId && (connectionFailed || !!spend),
    retry: false,
  });
  if (!managed && !connectionFailed) return null;
  const observed = [...new Set(models?.filter((model) => model === "claude-sonnet-5-6" || model === "claude-opus-5-6"))];
  const currency = new Intl.NumberFormat(locale, { style: "currency", currency: "USD" });
  const shownModel = status === "failed" && data?.model ? data.model : observed.join(", ");
  const charge = new Intl.NumberFormat(locale, { style: "currency", currency: "USD", maximumFractionDigits: 6 });
  return (
    <section className="shrink-0 space-y-1 border-b border-border px-4 py-2 text-caption" aria-label={t(($) => $.model_connections.run_source)}>
      <p>{t(($) => $.model_connections.run_source)}{shownModel && ` · ${shownModel}`}</p>
      {status === "completed" && data?.requests != null &&
        <p>{t(($) => $.model_connections.run_requests, { count: data.requests })}</p>}
      {status === "completed" && data?.charge_microusd != null &&
        <p>{t(($) => $.model_connections.run_charge, { amount: charge.format(data.charge_microusd / 1_000_000) })}</p>}
      {error && machine && <p>{t(($) => $.model_connections.runtime)}: {machine}</p>}
      {(spend || connectionFailed) && (
        <p role="status">
          {spend ? t(($) => $.model_connections.run_limit, {
            spent: currency.format(Number(spend[1]) / 1_000_000),
            remaining: currency.format(Number(spend[2]) / 1_000_000),
            required: currency.format(Number(spend[3]) / 1_000_000),
          }) : t(($) => $.model_connections.run_connection_failed)}{" "}
          {settings.data?.can_manage && workspace
            ? <a className="underline" href={`${paths.workspace(workspace.slug).settings()}?tab=model-connections`}>
                {t(($) => $.model_connections.title)}
              </a>
            : !spend && settings.data && t(($) => $.model_connections.run_contact_admin)}
        </p>
      )}
    </section>
  );
}
