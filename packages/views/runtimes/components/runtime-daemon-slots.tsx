"use client";

import { AlertTriangle } from "@multica/ui/icons";
import type { AgentRuntime } from "@multica/core/types";
import { CollectionEmptyValue } from "../../layout/collection-list";
import { useT } from "../../i18n";

/** The warning text when the runtime cap can never be reached, else null. */
export function useDaemonCapWarning(runtime: AgentRuntime): string | null {
  const { t } = useT("runtimes");
  const cap = runtime.max_concurrent_tasks;
  const max = runtime.daemon_slots?.max;
  if (cap == null || max == null || cap <= max) return null;
  return t(($) => $.detail.daemon_cap_warning, { cap, max });
}

/**
 * The runtime that stands for its machine in the machine list: the limit is
 * shared, so the highest cap decides whether to warn.
 */
export function machineSlotsRuntime(runtimes: AgentRuntime[]): AgentRuntime | undefined {
  return runtimes
    .filter((runtime) => runtime.daemon_slots)
    .sort((a, b) => (b.max_concurrent_tasks ?? 0) - (a.max_concurrent_tasks ?? 0))[0];
}

/** Runtime list cell: tasks running on the machine against its limit. */
export function DaemonSlotsCell({ runtime }: { runtime: AgentRuntime }) {
  const { t } = useT("runtimes");
  const warning = useDaemonCapWarning(runtime);
  const slots = runtime.daemon_slots;
  if (!slots) return <CollectionEmptyValue />;
  const cap = runtime.max_concurrent_tasks;
  return (
    <span className="flex min-w-0 items-center gap-1 tabular-nums">
      <span className="font-mono">{`${slots.active} / ${slots.max}`}</span>
      {cap != null && (
        <span className="truncate text-muted-foreground">{t(($) => $.list.slots_cap, { cap })}</span>
      )}
      {warning && (
        <span role="img" aria-label={warning} title={warning} className="shrink-0 text-warning">
          <AlertTriangle aria-hidden="true" className="size-3.5" />
        </span>
      )}
    </span>
  );
}
