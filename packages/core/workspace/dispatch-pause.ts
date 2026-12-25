import { useEffect, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { Workspace } from "../types";
import { workspaceKeys } from "./queries";

/** The pause part of `workspace.settings.dispatch` (server/internal/service/admit.go). */
export interface DispatchPause {
  reason: string;
  /** null: paused until someone resumes. */
  until: Date | null;
}

export interface DispatchPauseInput {
  reason?: string;
  until?: Date | null;
}

function asRecord(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
}

/** The active pause, or null. Anything malformed reads as "not paused". */
export function parseDispatchPause(settings: unknown, now = Date.now()): DispatchPause | null {
  const { paused, paused_reason, paused_until } = asRecord(asRecord(settings).dispatch);
  if (paused !== true) return null;
  let until: Date | null = null;
  if (paused_until !== undefined && paused_until !== null) {
    until = new Date(typeof paused_until === "string" ? paused_until : Number.NaN);
    // Also false for an unparsable date.
    if (!(until.getTime() > now)) return null;
  }
  return { reason: typeof paused_reason === "string" ? paused_reason : "", until };
}

// The longest delay setTimeout can hold.
const MAX_TIMER_MS = 2 ** 31 - 1;

/** parseDispatchPause that re-renders when the pause ends by itself. */
export function useDispatchPause(settings: unknown): DispatchPause | null {
  const [, setExpired] = useState(0);
  const pause = parseDispatchPause(settings);
  const endsAt = pause?.until?.getTime();
  useEffect(() => {
    if (endsAt === undefined) return;
    let timer: ReturnType<typeof setTimeout>;
    const arm = () => {
      const left = endsAt - Date.now();
      if (left <= 0) setExpired((n) => n + 1);
      else timer = setTimeout(arm, Math.min(left, MAX_TIMER_MS));
    };
    arm();
    return () => clearTimeout(timer);
  }, [endsAt]);
  return pause;
}

/** `settings` with the three pause keys set, or removed when `pause` is null. */
export function withDispatchPause(
  settings: unknown,
  pause: DispatchPauseInput | null,
): Record<string, unknown> {
  const next = { ...asRecord(settings) };
  const dispatch = { ...asRecord(next.dispatch) };
  delete dispatch.paused;
  delete dispatch.paused_reason;
  delete dispatch.paused_until;
  if (pause) {
    dispatch.paused = true;
    const reason = pause.reason?.trim();
    if (reason) dispatch.paused_reason = reason;
    if (pause.until) dispatch.paused_until = pause.until.toISOString();
  }
  if (Object.keys(dispatch).length > 0) next.dispatch = dispatch;
  else delete next.dispatch;
  return next;
}

/** Pause (input) or resume (null) a workspace's agent runs. */
export function useSetDispatchPause(wsId: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (pause: DispatchPauseInput | null) => {
      // PATCH replaces settings as a whole: merge onto the server's current
      // copy, not the cached one.
      const current = (await api.listWorkspaces()).find((ws) => ws.id === wsId);
      if (!current) throw new Error("Could not read the workspace settings");
      return api.updateWorkspace(wsId, { settings: withDispatchPause(current.settings, pause) });
    },
    onSuccess: (updated) => {
      qc.setQueryData(workspaceKeys.list(), (old: Workspace[] | undefined) =>
        old?.map((ws) => (ws.id === updated.id ? updated : ws)),
      );
    },
  });
}
