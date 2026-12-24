"use client";

import { useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import {
  newRuntimeOrderEntry,
  runtimeOrderOptions,
  startedRuntimeOrder,
  useSaveRuntimeOrder,
} from "@multica/core/agents/runtime-order";
import { useWorkspaceId } from "@multica/core/hooks";
import { isRuntimeUsableForUser } from "@multica/core/runtimes";
import { runtimeRateLimitsOptions } from "@multica/core/runtimes/queries";
import { runtimeReportsRateLimits, summarizeRateLimitViews } from "@multica/core/runtimes/rate-limits";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import { Server, Settings2 } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";
import { ObjectSection, ObjectSectionAction, ObjectSectionCard } from "../../layout/object-page";
import { ProviderLogo } from "../../runtimes/components/provider-logo";
import {
  FILL_TONE,
  TEXT_TONE,
  useMinuteTick,
  useRateLimitText,
  useWindowViews,
} from "../../runtimes/components/rate-limit-section";
import { buildRuntimeMachines, runtimeMachineId, runtimeRowLabel } from "../../runtimes/components/runtime-machines";

/** More choices than this belong in the full order, which `onManage` opens. */
const MAX_SUGGESTIONS = 2;

/** The machines an agent runs on, best first, with one click to add a backup. */
export function AgentWhereItRunsSection({
  agent,
  runtimes,
  currentUserId,
  onManage,
}: {
  agent: Agent;
  runtimes: AgentRuntime[];
  currentUserId: string | null;
  onManage: () => void;
}) {
  const { t } = useT("agents");
  const { data: order, isError } = useQuery(runtimeOrderOptions(useWorkspaceId(), agent.id));
  const save = useSaveRuntimeOrder(agent.id);
  const byId = useMemo(() => {
    const names = new Map<string, { runtime: AgentRuntime; machine: string; tool: string }>();
    for (const machine of buildRuntimeMachines(runtimes, { now: Date.now(), currentUserId })) {
      for (const runtime of machine.runtimes) {
        names.set(runtime.id, { runtime, machine: machine.title, tool: runtimeRowLabel(runtime, machine.title) });
      }
    }
    return names;
  }, [runtimes, currentUserId]);
  const nameOf = (id: string) => byId.get(id)?.machine ?? t(($) => $.runtime_order.unknown_runtime);

  const entries = order?.entries ?? [];
  const current = byId.get(agent.runtime_id)?.runtime;
  const listed = entries.map((entry) => ({ id: entry.runtime_id, blocked: entry.blocked }));
  // A runtime picked by hand need not be in the list, but the agent runs there.
  const rows = listed.some((row) => row.id === agent.runtime_id)
    ? listed
    : [
        { id: agent.runtime_id, blocked: current?.paused_at ? "paused" : current?.status === "offline" ? "offline" : "" },
        ...listed,
      ];
  const currentIndex = rows.findIndex((row) => row.id === agent.runtime_id);
  const nextIndex = rows.findIndex((row, index) => index > currentIndex && !row.blocked);
  const hasBackup = rows.length > 1;

  // Saving also ends a hold, so while one is on only the full order offers it.
  const suggestions = order && !order.held && !hasBackup && current && currentIndex === 0
    ? runtimes
        .filter((runtime) =>
          runtime.provider === current.provider &&
          runtimeMachineId(runtime) !== runtimeMachineId(current) &&
          runtime.status === "online" &&
          !runtime.paused_at &&
          isRuntimeUsableForUser(runtime, currentUserId))
        .slice(0, MAX_SUGGESTIONS)
    : [];
  const addBackup = (id: string) => {
    // The same tool runs there, so the model settings carry over. Arguments can
    // hold paths and credentials of one machine, so they do not.
    const backup = newRuntimeOrderEntry(id, {
      model: agent.model ?? "",
      thinking_level: agent.thinking_level ?? "",
      service_tier: agent.service_tier ?? "",
    });
    void save.mutateAsync([...startedRuntimeOrder(agent, entries), backup]).then(
      () => toast.success(t(($) => $.runtime_order.where.added, { name: nameOf(id) })),
      (err: unknown) =>
        toast.error(err instanceof Error && err.message ? err.message : t(($) => $.runtime_order.save_failed)),
    );
  };

  const notes = order
    ? [
        !hasBackup && t(($) => $.runtime_order.where.no_backup, { name: nameOf(agent.runtime_id) }),
        order.held && t(($) => $.runtime_order.state_held),
        !order.enabled && t(($) => $.runtime_order.state_off),
      ].filter(Boolean)
    : isError ? [t(($) => $.runtime_order.load_failed)] : [];

  return (
    <ObjectSection
      title={t(($) => $.runtime_order.where.title)}
      count={order?.enabled && !order.held && hasBackup ? <span className="max-sm:hidden">{t(($) => $.runtime_order.where.caption)}</span> : null}
      action={
        <ObjectSectionAction icon={Settings2} onClick={onManage}>
          {t(($) => $.runtime_order.where.manage)}
        </ObjectSectionAction>
      }
    >
      <ObjectSectionCard>
        <ol className="divide-y">
          {rows.map(({ id, blocked }, index) => (
            <MachineRow key={id} position={index + 1} known={byId.get(id)} name={nameOf(id)} current={index === currentIndex}>
              {index === currentIndex && (
                <span className="font-medium text-brand">{t(($) => $.runtime_order.where.runs_here)}</span>
              )}
              {blocked ? (
                <span className="text-warning">
                  {t(($) => $.runtime_order.blocked[blocked as "offline"], {
                    defaultValue: t(($) => $.runtime_order.blocked_unknown),
                  })}
                </span>
              ) : index !== currentIndex ? (
                <span className="text-muted-foreground">
                  {index === nextIndex ? t(($) => $.runtime_order.where.next_backup) : t(($) => $.runtime_order.ready)}
                </span>
              ) : null}
            </MachineRow>
          ))}
          {suggestions.map(({ id }) => (
            <MachineRow key={id} known={byId.get(id)} name={nameOf(id)} current={false}>
              <Button
                size="sm"
                variant="outline"
                disabled={save.isPending}
                aria-label={`${t(($) => $.runtime_order.where.use_as_backup)}: ${nameOf(id)}`}
                onClick={() => addBackup(id)}
              >
                {t(($) => $.runtime_order.where.use_as_backup)}
              </Button>
            </MachineRow>
          ))}
        </ol>
      </ObjectSectionCard>
      {notes.map((note) => (
        <p key={note as string} className="text-caption text-muted-foreground">{note}</p>
      ))}
    </ObjectSection>
  );
}

function MachineRow({
  position,
  known,
  name,
  current,
  children,
}: {
  position?: number;
  known?: { runtime: AgentRuntime; tool: string };
  name: string;
  current: boolean;
  children: React.ReactNode;
}) {
  return (
    <li className="flex min-h-14 flex-wrap items-center gap-x-3 gap-y-1 px-4 py-2.5">
      <span className="w-3 shrink-0 text-caption tabular-nums text-muted-foreground">{position}</span>
      <span
        className={cn(
          "flex size-8 shrink-0 items-center justify-center rounded-full border",
          current ? "border-brand" : "border-dashed border-input",
        )}
      >
        {known ? <ProviderLogo provider={known.runtime.provider} className="size-4" /> : <Server className="size-4 text-muted-foreground" />}
      </span>
      <div className="min-w-0 flex-1">
        <p className="truncate text-body font-medium">{name}</p>
        {known && known.tool !== name && <p className="truncate text-caption text-muted-foreground">{known.tool}</p>}
      </div>
      {known && runtimeReportsRateLimits(known.runtime.provider) && <QuotaLeft runtimeId={known.runtime.id} />}
      <div className="flex shrink-0 items-center justify-end gap-2 text-label sm:min-w-32">{children}</div>
    </li>
  );
}

/** The window closest to its limit, in the words the runtime page uses. */
function QuotaLeft({ runtimeId }: { runtimeId: string }) {
  const text = useRateLimitText();
  const { data } = useQuery(runtimeRateLimitsOptions(runtimeId));
  const view = summarizeRateLimitViews(useWindowViews(data?.rate_limits, useMinuteTick()))?.tightest;
  const usage = view && (view.hasReset ? text.usageShort(view) : text.usage(view));
  if (!view || !usage) return null;
  const left = view.hasReset ? 100 : view.limited ? 0 : Math.min(Math.max(view.remaining ?? 0, 0), 100);
  return (
    <div className="flex min-w-0 items-center gap-2 max-sm:order-last max-sm:w-full max-sm:pl-17">
      <span className="h-1 w-16 shrink-0 overflow-hidden rounded-full bg-foreground/10" aria-hidden="true">
        <span
          className={cn("block h-full rounded-full", view.hasReset ? "bg-muted-foreground/25" : FILL_TONE[view.tone])}
          style={{ width: `${left}%` }}
        />
      </span>
      <span className={cn("truncate text-caption tabular-nums text-muted-foreground", TEXT_TONE[view.tone])}>
        {`${usage} · ${text.windowLabel(view.window)}`}
      </span>
    </div>
  );
}
