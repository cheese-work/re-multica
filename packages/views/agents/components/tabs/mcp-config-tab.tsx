"use client";

import { useMemo } from "react";
import {
  Loader2,
  Lock,
  Plus,
  RefreshCw,
  Server,
} from "@multica/ui/icons";
import { useQuery } from "@tanstack/react-query";
import type { Agent, AgentRuntime, WorkspaceMcpServer } from "@multica/core/types";
import { ApiError } from "@multica/core/api";
import { providerRuntimeMcpWinsNameClash } from "@multica/core/agents";
import {
  isRuntimeUsableForUser,
  runtimeCapabilitiesOptions,
  runtimeDisplayLabel,
} from "@multica/core/runtimes";
import {
  agentMcpServersOptions,
  workspaceMcpServersOptions,
} from "@multica/core/workspace/queries";
import {
  useAddAgentMcpServer,
  useRemoveAgentMcpServer,
  useSetAgentMcpServerEnabled,
} from "@multica/core/workspace/mutations";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@multica/ui/components/ui/dropdown-menu";
import { Switch } from "@multica/ui/components/ui/switch";
import { toast } from "sonner";
import {
  McpRemoveButton,
  McpTransportIcon,
} from "../../../common/mcp-server-row";
import { useT } from "../../../i18n";
import { listManagedMcpServers, mcpTransportLabel } from "./mcp-config-model";

export function McpConfigTab({
  agent,
  runtime,
  currentUserId,
  canEdit = true,
}: {
  agent: Agent;
  runtime: AgentRuntime | null;
  currentUserId?: string | null;
  /**
   * Whether this viewer may change the agent. A member without it can still
   * read the inventory — it carries no credential material — but every write
   * affordance is hidden rather than left to 403 on click.
   */
  canEdit?: boolean;
}) {
  const { t } = useT("agents");
  const canReadRuntime =
    runtime != null && isRuntimeUsableForUser(runtime, currentUserId ?? null);
  const runtimeId =
    runtime?.runtime_mode === "local" &&
    runtime.status === "online" &&
    canReadRuntime
      ? runtime.id
      : null;
  const runtimeQuery = useQuery(runtimeCapabilitiesOptions(runtimeId));
  // Antigravity keeps its own server on a name clash and the run fails, so a
  // shadowed runtime server is a conflict there, not an override.
  const runtimeWinsNameClash = providerRuntimeMcpWinsNameClash(runtime?.provider);
  // The workspace MCP servers ASSIGNED to this agent, plus the library to pick
  // from (GH #6062). A library entry does nothing until it is added here, and
  // each assignment carries its own toggle. The API returns names and
  // transports only — never the stored credentials.
  const assignedQuery = useQuery(agentMcpServersOptions(agent.id));
  const libraryQuery = useQuery(
    workspaceMcpServersOptions(agent.workspace_id ?? ""),
  );
  const addServer = useAddAgentMcpServer(agent.id);
  const setServerEnabled = useSetAgentMcpServerEnabled(agent.id);
  const removeServer = useRemoveAgentMcpServer(agent.id);
  const redacted = agent.mcp_config_redacted === true;
  const managedServers = useMemo(
    () => listManagedMcpServers(agent.mcp_config),
    [agent.mcp_config],
  );
  const assignedServers = assignedQuery.data ?? [];
  const assignedIds = useMemo(
    () => new Set(assignedServers.map((server) => server.id)),
    [assignedServers],
  );
  // What is still available to assign. An entry the agent already has is not
  // offered again.
  const availableServers = (libraryQuery.data ?? []).filter(
    (server) => !assignedIds.has(server.id),
  );
  const effectiveNames = new Set(
    assignedServers
      .filter((server) => server.enabled !== false)
      .map((server) => server.name),
  );

  // Assignment writes return the agent's resulting list, so failures surface
  // as a toast and the cache re-syncs from the server rather than a guess.
  const runAssignmentAction = async (action: () => Promise<unknown>) => {
    try {
      await action();
    } catch (error) {
      toast.error(
        error instanceof Error && error.message
          ? error.message
          : t(($) => $.tab_body.mcp_config.workspace_action_failed),
      );
    }
  };

  const handleAddWorkspaceServer = (serverId: string) =>
    runAssignmentAction(async () => {
      await addServer.mutateAsync(serverId);
      toast.success(t(($) => $.tab_body.mcp_config.workspace_added_toast));
    });

  const handleToggleWorkspaceServer = (serverId: string, enabled: boolean) =>
    runAssignmentAction(() => setServerEnabled.mutateAsync({ serverId, enabled }));

  const handleRemoveWorkspaceServer = (serverId: string) =>
    runAssignmentAction(async () => {
      await removeServer.mutateAsync(serverId);
      toast.success(t(($) => $.tab_body.mcp_config.workspace_removed_toast));
    });

  return (
    <div className="space-y-6">
      {(redacted || managedServers.length > 0) && (
        <section className="space-y-3">
          <h3 className="text-body font-medium">
            {t(($) => $.tab_body.mcp_config.managed_title)}
          </h3>
          <p className="text-caption text-muted-foreground">
            {t(($) => $.tab_body.mcp_config.legacy_hint)}
          </p>
          {redacted ? (
            <div className="flex items-start gap-2 rounded-lg border px-4 py-3">
              <Lock
                className="mt-0.5 h-4 w-4 text-muted-foreground"
                aria-hidden="true"
              />
              <div>
                <p className="text-body font-medium">
                  {t(($) => $.tab_body.mcp_config.redacted_title)}
                </p>
                <p className="mt-1 text-caption text-muted-foreground">
                  {t(($) => $.tab_body.mcp_config.redacted_hint)}
                </p>
              </div>
            </div>
          ) : (
            <McpServerList
              servers={managedServers}
              disabledLabel={t(($) => $.tab_body.mcp_config.agent_disabled_badge)}
            />
          )}
        </section>
      )}

      <section className="space-y-3">
        <div className="flex items-center justify-between gap-4">
          <h3 className="text-body font-medium">
            {t(($) => $.tab_body.mcp_config.workspace_title)}
          </h3>
          {canEdit && availableServers.length > 0 && (
            <McpWorkspaceServerPicker
              servers={availableServers}
              disabled={addServer.isPending}
              onSelect={(serverId) => void handleAddWorkspaceServer(serverId)}
            />
          )}
        </div>
        {assignedQuery.isLoading ? (
          <McpNotice
            loading
            text={t(($) => $.tab_body.mcp_config.workspace_loading)}
          />
        ) : assignedServers.length > 0 ? (
          <ul className="divide-y rounded-lg border bg-surface-raised/40">
            {assignedServers.map((server) => (
              <McpWorkspaceServerRow
                key={server.id}
                server={server}
                canEdit={canEdit}
                busy={setServerEnabled.isPending || removeServer.isPending}
                onToggle={(enabled) => void handleToggleWorkspaceServer(server.id, enabled)}
                onRemove={() => void handleRemoveWorkspaceServer(server.id)}
              />
            ))}
          </ul>
        ) : (
          <McpNotice
            text={
              (libraryQuery.data ?? []).length === 0
                ? t(($) => $.tab_body.mcp_config.workspace_library_empty)
                : t(($) => $.tab_body.mcp_config.workspace_none_assigned)
            }
          />
        )}
      </section>

      <section className="space-y-3">
        <div className="flex items-center justify-between gap-4">
          {/* The machine name moves into the heading — it is the only part of
              the old description that told the reader anything. */}
          <h3 className="min-w-0 truncate text-body font-medium">
            {runtime
              ? t(($) => $.tab_body.mcp_config.runtime_title_named, {
                  runtime: runtimeDisplayLabel(runtime),
                })
              : t(($) => $.tab_body.mcp_config.runtime_title)}
          </h3>
          {runtimeId && (
            <Button
              variant="ghost"
              size="sm"
              onClick={() => runtimeQuery.refetch()}
              disabled={runtimeQuery.isFetching}
            >
              <RefreshCw
                className={
                  runtimeQuery.isFetching
                    ? "h-3.5 w-3.5 animate-spin motion-reduce:animate-none"
                    : "h-3.5 w-3.5"
                }
                aria-hidden="true"
              />
              {t(($) => $.tab_body.mcp_config.refresh_action)}
            </Button>
          )}
        </div>
        {!runtime ? (
          <McpNotice text={t(($) => $.tab_body.mcp_config.runtime_missing)} />
        ) : !canReadRuntime ? (
          <McpNotice text={t(($) => $.tab_body.mcp_config.runtime_forbidden)} />
        ) : runtime.status !== "online" ? (
          <McpNotice text={t(($) => $.tab_body.mcp_config.runtime_offline)} />
        ) : runtimeQuery.isLoading ? (
          <McpNotice
            loading
            text={t(($) => $.tab_body.mcp_config.runtime_discovering)}
          />
        ) : runtimeQuery.isError ? (
          <McpNotice
            text={
              runtimeQuery.error instanceof ApiError &&
              runtimeQuery.error.status === 403
                ? t(($) => $.tab_body.mcp_config.runtime_forbidden)
                : t(($) => $.tab_body.mcp_config.runtime_failed)
            }
          />
        ) : runtimeQuery.data?.mcpSupported !== true ? (
          <McpNotice
            text={t(($) => $.tab_body.mcp_config.runtime_unsupported)}
          />
        ) : runtimeQuery.data.mcpServers.length === 0 ? (
          <McpNotice text={t(($) => $.tab_body.mcp_config.runtime_empty)} />
        ) : (
          <>
            {runtimeWinsNameClash && (
              <p className="text-caption text-muted-foreground">
                {t(($) => $.tab_body.mcp_config.runtime_always_loaded_hint)}
              </p>
            )}
            <McpServerList
              servers={runtimeQuery.data.mcpServers.map((server) => ({
                name: server.name,
                transport: server.transport || "unknown",
                enabled: server.enabled,
                source: server.source,
                overridden: effectiveNames.has(server.name),
              }))}
              disabledLabel={t(($) => $.tab_body.mcp_config.runtime_disabled_badge)}
              overriddenLabel={
                runtimeWinsNameClash
                  ? t(($) => $.tab_body.mcp_config.runtime_conflict_badge)
                  : t(($) => $.tab_body.mcp_config.runtime_overridden_badge)
              }
            />
          </>
        )}
      </section>
    </div>
  );
}

type McpServerView = {
  name: string;
  transport: string;
  enabled: boolean;
  source?: string;
  overridden?: boolean;
};

/**
 * One workspace server assigned to this agent: the per-agent toggle plus the
 * affordance to take it away. The entry itself is never shown — it is
 * write-only and lives in workspace Settings.
 */
function McpWorkspaceServerRow({
  server,
  canEdit,
  busy,
  onToggle,
  onRemove,
}: {
  server: WorkspaceMcpServer;
  canEdit: boolean;
  busy: boolean;
  onToggle: (enabled: boolean) => void;
  onRemove: () => void;
}) {
  const { t } = useT("agents");
  const enabled = server.enabled !== false;
  return (
    <li className="group flex min-h-16 items-center gap-3 px-4 py-3 transition-colors hover:bg-muted/30">
      <McpTransportIcon transport={server.transport} />
      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-body font-medium">{server.name}</span>
        </div>
        <p className="text-caption text-muted-foreground">
          {mcpTransportLabel(server.transport)}
        </p>
      </div>
      {canEdit && (
        <div className="flex shrink-0 items-center gap-0.5 text-muted-foreground">
          <Switch
            checked={enabled}
            disabled={busy}
            onCheckedChange={onToggle}
            aria-label={t(($) => $.tab_body.mcp_config.workspace_toggle_aria, {
              name: server.name,
            })}
          />
          <div className="mx-1 h-4 w-px bg-surface-border" aria-hidden="true" />
          <McpRemoveButton
            disabled={busy}
            onClick={onRemove}
            ariaLabel={t(($) => $.tab_body.mcp_config.workspace_remove_aria, {
              name: server.name,
            })}
            tooltipLabel={t(($) => $.tab_body.mcp_config.workspace_remove_action)}
          />
        </div>
      )}
      {!canEdit && !enabled && (
        <Badge variant="secondary">
          {t(($) => $.tab_body.mcp_config.workspace_disabled_badge)}
        </Badge>
      )}
    </li>
  );
}

/** Picks an unassigned workspace server to give to this agent. */
function McpWorkspaceServerPicker({
  servers,
  disabled,
  onSelect,
}: {
  servers: WorkspaceMcpServer[];
  disabled: boolean;
  onSelect: (serverId: string) => void;
}) {
  const { t } = useT("agents");
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <Button size="sm" variant="outline" disabled={disabled}>
            <Plus aria-hidden="true" />
            {t(($) => $.tab_body.mcp_config.workspace_add_action)}
          </Button>
        }
      />
      {/* Flush with the trigger's edges (`--anchor-width` is the trigger's own
          width), free to grow for a long name, and capped so a workspace with
          many servers scrolls instead of running off the viewport. */}
      <DropdownMenuContent
        align="end"
        className="max-h-72 min-w-(--anchor-width) max-w-[min(20rem,var(--available-width))]"
      >
        {servers.map((server) => (
          <DropdownMenuItem
            key={server.id}
            className="gap-3"
            onClick={() => onSelect(server.id)}
          >
            <span className="min-w-0 flex-1 truncate">{server.name}</span>
            <span className="shrink-0 text-caption text-muted-foreground">
              {mcpTransportLabel(server.transport)}
            </span>
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function McpServerList({
  servers,
  disabledLabel,
  overriddenLabel,
}: {
  servers: McpServerView[];
  disabledLabel: string;
  overriddenLabel?: string;
}) {
  return (
    <ul className="divide-y rounded-lg border bg-surface-raised/40">
      {servers.map((server) => (
        <li
          key={server.name}
          className="group flex min-h-16 items-center gap-3 px-4 py-3 transition-colors hover:bg-muted/30"
        >
          <McpTransportIcon transport={server.transport} />
          <div className="min-w-0 flex-1">
            <p className="truncate text-body font-medium">{server.name}</p>
            <p className="text-caption text-muted-foreground">
              {mcpTransportLabel(server.transport)}
            </p>
            {server.source ? (
              <p className="text-caption text-muted-foreground">
                {server.source}
              </p>
            ) : null}
          </div>
          {server.overridden && overriddenLabel ? (
            <Badge variant="outline">{overriddenLabel}</Badge>
          ) : !server.enabled ? (
            <Badge variant="outline">{disabledLabel}</Badge>
          ) : null}
        </li>
      ))}
    </ul>
  );
}

function McpNotice({ text, loading = false }: { text: string; loading?: boolean }) {
  return (
    <div className="flex items-center gap-2 rounded-lg border border-dashed px-4 py-6 text-caption text-muted-foreground">
      {loading ? (
        <Loader2
          className="h-4 w-4 animate-spin motion-reduce:animate-none"
          aria-hidden="true"
        />
      ) : (
        <Server className="h-4 w-4" aria-hidden="true" />
      )}
      {text}
    </div>
  );
}
