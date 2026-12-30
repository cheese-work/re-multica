"use client";

import { useEffect, useRef, useState } from "react";
import { toast } from "sonner";
import type { AgentRuntime } from "@multica/core/types";
import { useWorkspaceId } from "@multica/core/hooks";
import {
  AGENT_MAX_CONCURRENT_TASKS_MAX,
  AGENT_MAX_CONCURRENT_TASKS_MIN,
} from "@multica/core/agents";
import { useUpdateRuntime } from "@multica/core/runtimes/mutations";
import { isImeComposing } from "@multica/core/utils";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { cn } from "@multica/ui/lib/utils";
import { useSaveOnLeave } from "../../common/use-save-on-leave";
import { useT } from "../../i18n";

/** Empty means no limit. An undefined result indicates an invalid draft. */
export function parseRuntimeConcurrencyDraft(
  draft: string,
  min = AGENT_MAX_CONCURRENT_TASKS_MIN,
  max = AGENT_MAX_CONCURRENT_TASKS_MAX,
): number | null | undefined {
  const trimmed = draft.trim();
  if (trimmed === "") return null;
  const next = Number(trimmed);
  return Number.isInteger(next) && next >= min && next <= max ? next : undefined;
}

/**
 * Edit a runtime's task cap or the machine-wide daemon limit. Only the
 * runtime cap can be cleared, and only it saves when leaving the page.
 */
export function RuntimeConcurrencyField({
  runtime,
  canEdit,
  target = "runtime",
  allowOfflineDraft = false,
}: {
  runtime: AgentRuntime;
  canEdit: boolean;
  target?: "runtime" | "daemon";
  allowOfflineDraft?: boolean;
}) {
  const { t } = useT("runtimes");
  const wsId = useWorkspaceId();
  const updateRuntime = useUpdateRuntime(wsId);
  const daemon = target === "daemon";
  const slots = daemon ? runtime.daemon_slots : undefined;
  const value = daemon ? ((slots?.pending_max || slots?.max) ?? null) : runtime.max_concurrent_tasks ?? null;
  const min = daemon ? 1 : AGENT_MAX_CONCURRENT_TASKS_MIN;
  const max = daemon ? 100 : AGENT_MAX_CONCURRENT_TASKS_MAX;
  const id = daemon ? "runtime-daemon-limit" : "runtime-concurrency";
  const toDraft = (v: number | null) => (v === null ? "" : String(v));
  const [draft, setDraft] = useState(toDraft(value));
  const [stagedDraft, setStagedDraft] = useState<string | null>(null);
  const waiting = allowOfflineDraft && (runtime.status !== "online" || !slots);
  const inputRef = useRef<HTMLInputElement>(null);
  useSaveOnLeave(() => {
    if (!daemon) inputRef.current?.blur();
  });

  useEffect(() => setDraft(toDraft(value)), [value]);

  if (daemon && !slots && !allowOfflineDraft) return null;
  if (!daemon && !canEdit) {
    return (
      <span className="font-mono text-caption tabular-nums text-muted-foreground">
        {value ?? t(($) => $.detail.concurrency_none)}
      </span>
    );
  }

  const commit = () => {
    if (waiting || updateRuntime.isPending) return;
    const next = parseRuntimeConcurrencyDraft(stagedDraft ?? draft, min, max);
    if (next === undefined || (daemon && next === null)) {
      setStagedDraft(null);
      setDraft(toDraft(value));
      return;
    }
    if (next === value) {
      if (allowOfflineDraft) setStagedDraft(null);
      return;
    }
    const patch = daemon && next !== null ? { daemon_max_concurrent_tasks: next } : { max_concurrent_tasks: next };
    void updateRuntime
      .mutateAsync({ runtimeId: runtime.id, patch })
      .then(() => setStagedDraft(null))
      .catch((err: unknown) => {
        setDraft(toDraft(value));
        toast.error(
          err instanceof Error && err.message
            ? err.message
            : t(($) => $.detail.toast_concurrency_failed),
        );
      });
  };

  const control = canEdit && (
    <>
      <label htmlFor={id} className="mb-1 block text-caption">
        {t(($) => allowOfflineDraft ? $.sandbox.edit_slots : daemon ? $.detail.daemon_limit_title : $.detail.runtime_concurrency_label)}
      </label>
      <Input
        ref={inputRef}
        id={id}
        type="number"
        name={id}
        autoComplete="off"
        inputMode="numeric"
        min={min}
        max={max}
        placeholder={daemon ? undefined : t(($) => $.detail.concurrency_none)}
        value={stagedDraft ?? draft}
        onChange={(event) => (allowOfflineDraft ? setStagedDraft : setDraft)(event.target.value)}
        onBlur={allowOfflineDraft ? undefined : commit}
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
      {allowOfflineDraft && (
        <Button className="mt-2" size="sm" variant="outline" onClick={commit}
          disabled={waiting || stagedDraft === null || updateRuntime.isPending}>
          {t(($) => $.machine.rename_dialog.save)}
        </Button>
      )}
      {waiting && <p className="mt-1 text-caption text-muted-foreground">{t(($) => $.sandbox.slots_wait)}</p>}
    </>
  );

  return (
    <div className={daemon ? "mt-3" : undefined}>
      {control}
      {slots && (
        <p className="mt-1 text-caption text-muted-foreground">
          {t(($) => allowOfflineDraft ? $.sandbox.daemon_slots_usage : $.detail.daemon_slots_usage, { active: slots.active, max: slots.max })}
        </p>
      )}
      {canEdit && (
        <p className={cn("text-caption text-muted-foreground", !daemon && "mt-1")}>
          {t(($) => allowOfflineDraft ? $.sandbox.daemon_slots_hint : daemon ? $.detail.daemon_limit_hint : $.detail.concurrency_hint, { min, max })}
        </p>
      )}
      {!!slots?.pending_max && (
        <p role="status" className="text-caption text-muted-foreground">
          {t(($) => $.detail.daemon_limit_pending, { value: slots.pending_max })}
        </p>
      )}
    </div>
  );
}
