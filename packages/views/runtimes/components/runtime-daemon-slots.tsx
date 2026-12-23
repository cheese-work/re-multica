"use client";

import { useEffect, useState } from "react";
import { toast } from "sonner";
import { AlertTriangle } from "@multica/ui/icons";
import type { AgentRuntime } from "@multica/core/types";
import { useWorkspaceId } from "@multica/core/hooks";
import { useUpdateRuntime } from "@multica/core/runtimes/mutations";
import { isImeComposing } from "@multica/core/utils";
import { CollectionEmptyValue } from "../../layout/collection-list";
import { Input } from "@multica/ui/components/ui/input";
import { useT } from "../../i18n";

// The range the server and daemon accept.
const DAEMON_LIMIT_MIN = 1;
const DAEMON_LIMIT_MAX = 100;

/** The warning text when the runtime cap can never be reached, else null. */
function useCapWarning(runtime: AgentRuntime): string | null {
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
  const warning = useCapWarning(runtime);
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

/** Runtime detail: the daemon's machine-wide task limit, editable live. */
export function DaemonSlotsField({
  runtime,
  canEdit,
}: {
  runtime: AgentRuntime;
  canEdit: boolean;
}) {
  const { t } = useT("runtimes");
  const wsId = useWorkspaceId();
  const updateRuntime = useUpdateRuntime(wsId);
  const warning = useCapWarning(runtime);
  const slots = runtime.daemon_slots;
  const value = slots?.pending_max || slots?.max;
  const [draft, setDraft] = useState(String(value ?? ""));

  useEffect(() => setDraft(String(value ?? "")), [value]);

  if (!slots) return null;

  const commit = () => {
    const next = Number(draft);
    if (!Number.isInteger(next) || next < DAEMON_LIMIT_MIN || next > DAEMON_LIMIT_MAX) {
      setDraft(String(value));
      return;
    }
    if (next === value) return;
    void updateRuntime
      .mutateAsync({ runtimeId: runtime.id, patch: { daemon_max_concurrent_tasks: next } })
      .catch((err: unknown) => {
        setDraft(String(value));
        toast.error(
          err instanceof Error && err.message
            ? err.message
            : t(($) => $.detail.toast_concurrency_failed),
        );
      });
  };

  return (
    <div className="mt-3">
      {canEdit && (
        <>
          <label htmlFor="runtime-daemon-limit" className="mb-1 block text-caption">
            {t(($) => $.detail.daemon_limit_title)}
          </label>
          <Input
            id="runtime-daemon-limit"
            type="number"
            name="runtime-daemon-limit"
            autoComplete="off"
            inputMode="numeric"
            min={DAEMON_LIMIT_MIN}
            max={DAEMON_LIMIT_MAX}
            value={draft}
            onChange={(event) => setDraft(event.target.value)}
            onBlur={commit}
            onKeyDown={(event) => {
              if (isImeComposing(event)) return;
              if (event.key === "Enter") {
                event.preventDefault();
                commit();
              }
            }}
            disabled={updateRuntime.isPending}
            className="font-mono tabular-nums"
          />
        </>
      )}
      <p className="mt-1 text-caption text-muted-foreground">
        {t(($) => $.detail.daemon_slots_usage, { active: slots.active, max: slots.max })}
      </p>
      {canEdit && (
        <p className="text-caption text-muted-foreground">
          {t(($) => $.detail.daemon_limit_hint, { min: DAEMON_LIMIT_MIN, max: DAEMON_LIMIT_MAX })}
        </p>
      )}
      {!!slots.pending_max && (
        <p role="status" className="text-caption text-muted-foreground">
          {t(($) => $.detail.daemon_limit_pending, { value: slots.pending_max })}
        </p>
      )}
      {warning && (
        <p role="alert" className="mt-1 text-caption text-warning">
          {warning}
        </p>
      )}
    </div>
  );
}
