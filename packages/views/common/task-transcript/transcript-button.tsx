"use client";

import { useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { ScrollText } from "@multica/ui/icons";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { cn } from "@multica/ui/lib/utils";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@multica/ui/components/ui/tooltip";
import { api } from "@multica/core/api";
import {
  chatKeys,
  isTaskMessageTaskId,
  taskMessagesOptions,
} from "@multica/core/chat/queries";
import { ISSUE_REALTIME_FALLBACK_POLL_MS } from "@multica/core/issues/queries";
import {
  useOptionalWS,
  useTaskMessageSubscription,
  type WSStatus,
} from "@multica/core/realtime";
import type { AgentTask } from "@multica/core/types/agent";
import type { TaskMessagePayload } from "@multica/core/types/events";
import { useT } from "../../i18n";
import { AgentTranscriptDialog } from "./agent-transcript-dialog";
import { buildTimeline, type TimelineItem } from "./build-timeline";

interface TranscriptButtonProps {
  task: AgentTask;
  agentName: string;
  /**
   * Pre-loaded timeline. When provided the button skips the fetch and opens
   * the dialog immediately — used by surfaces that already own an accumulating
   * timeline. Omit for terminal tasks; the button will fetch via
   * `api.listTaskMessages` when the dialog opens and cache the result. Omit for
   * live tasks too: the button then subscribes to the shared task-messages
   * cache so the dialog keeps growing as new events arrive.
   */
  items?: TimelineItem[];
  isLive?: boolean;
  className?: string;
  title?: string;
  renderButton?: boolean;
  open?: boolean;
  /**
   * `fromKeyboard` reports how the open was requested, so a parent that hosts
   * the dialog on another instance can hand it back as `finalFocus`.
   */
  onOpenChange?: (open: boolean, fromKeyboard?: boolean) => void;
  /**
   * Whether focus returns to the trigger on close. Only a dialog-owning
   * instance needs this: one that renders the dialog for a trigger living
   * somewhere else never sees the click that would tell it.
   */
  finalFocus?: boolean;
  /**
   * Optional content rendered above the transcript event list. Used to
   * surface autopilot webhook payloads inline with the run history.
   */
  headerSlot?: React.ReactNode;
}

/**
 * Compact icon-button that opens the full transcript dialog. Used on any
 * surface that lists agent tasks (issue activity card, agent detail
 * activity tab). Owns its own dialog state and lazy-load — the parent
 * just drops it in.
 *
 * Three data modes:
 *  - Provided items: parent owns the timeline, we just render it.
 *  - Live cache: `isLive` with no provided items and a persisted task id —
 *    subscribe to the shared `["task-messages", taskId]` cache (seeded by the
 *    WS `task:message` stream) so the open dialog keeps growing in real time,
 *    and force a seq-merged backfill on open to heal any WS reconnect gap.
 *  - Lazy: terminal tasks fetch once on open and cache locally.
 */
export function TranscriptButton({
  task,
  agentName,
  items: providedItems,
  isLive = false,
  className,
  title = "View transcript",
  renderButton = true,
  open: controlledOpen,
  onOpenChange: controlledOnOpenChange,
  finalFocus,
  headerSlot,
}: TranscriptButtonProps) {
  const [uncontrolledOpen, setUncontrolledOpen] = useState(false);
  // A click carrying no detail count came from Enter/Space. Only that reader
  // gets focus handed back when the dialog closes: after a pointer open it
  // would return a focus ring and this button's tooltip on Esc.
  const [fromKeyboard, setFromKeyboard] = useState(false);
  // A dialog-owning parent knows better than this instance's own clicks —
  // when the trigger lives elsewhere, those never happen.
  const returnFocus = finalFocus ?? fromKeyboard;
  const { t } = useT("issues");
  const [loaded, setLoaded] = useState<{ taskId: string; items: TimelineItem[] | null }>();
  const open = controlledOpen ?? uncontrolledOpen;
  const setOpen = controlledOnOpenChange ?? setUncontrolledOpen;

  // Live cache mode: the running task feeds the shared task-messages cache, so
  // we render straight off that cache instead of a one-shot local snapshot.
  const liveCacheMode =
    isLive && providedItems === undefined && isTaskMessageTaskId(task.id);

  // Latch the live path for the duration of an open session. The parent flips
  // `isLive` to false the moment the task finishes; without the latch the
  // dialog would drop to empty `loadedItems` mid-view. Staying on the cache
  // path keeps every delivered seq on screen and lets the dialog take a final
  // authoritative backfill on the running→terminal transition.
  const [liveSession, setLiveSession] = useState(false);
  useEffect(() => {
    if (!open) {
      setLiveSession(false);
      return;
    }
    if (liveCacheMode) {
      setLiveSession(true);
    }
  }, [liveCacheMode, open]);

  const showLive = liveCacheMode || liveSession;
  const snapshot = loaded?.taskId === task.id ? loaded : undefined;
  const needsSnapshot = open && !showLive && providedItems === undefined && !snapshot;
  useEffect(() => {
    if (!needsSnapshot) return;
    let cancelled = false;
    api.listTaskMessages(task.id)
      .then((messages) => {
        if (!cancelled) setLoaded({ taskId: task.id, items: buildTimeline(messages) });
      })
      .catch(() => {
        if (!cancelled) setLoaded({ taskId: task.id, items: null });
      });
    return () => { cancelled = true; };
  }, [needsSnapshot, task.id]);

  const handleClick = (e: React.MouseEvent) => {
    e.preventDefault();
    e.stopPropagation();
    const keyboard = e.detail === 0;
    setFromKeyboard(keyboard);
    setOpen(true, keyboard);
  };

  useEffect(() => {
    if (!open) return;

    const handleGlobalNavigate = () => {
      setOpen(false);
    };

    window.addEventListener("multica:navigate", handleGlobalNavigate);
    return () => {
      window.removeEventListener("multica:navigate", handleGlobalNavigate);
    };
  }, [open, setOpen]);

  return (
    <>
      {renderButton ? (
        <Tooltip>
          <TooltipTrigger
            render={<button type="button" />}
            onClick={handleClick}
            aria-label={title}
            className={cn(
              "flex items-center justify-center rounded-xs p-1 text-muted-foreground hover:text-foreground hover:bg-accent/50 transition-colors",
              className,
            )}
          >
            <ScrollText className="h-3.5 w-3.5" />
          </TooltipTrigger>
          <TooltipContent>{title}</TooltipContent>
        </Tooltip>
      ) : null}

      {open &&
        (showLive ? (
          <LiveTranscriptDialog
            task={task}
            agentName={agentName}
            isLive={isLive}
            onOpenChange={setOpen}
            finalFocus={returnFocus}
            headerSlot={headerSlot}
          />
        ) : (
          <AgentTranscriptDialog
            open={open}
            onOpenChange={setOpen}
            task={task}
            items={providedItems ?? snapshot?.items ?? []}
            agentName={agentName}
            isLive={isLive}
            finalFocus={returnFocus}
            headerSlot={headerSlot}
            contentState={needsSnapshot ? (
              <p role="status" className="text-body text-muted-foreground">{t(($) => $.inline_run.loading)}</p>
            ) : providedItems === undefined && snapshot?.items === null ? (
              <div role="alert" className="text-body text-destructive">
                {t(($) => $.inline_run.load_failed)}
                <button className="ml-2 underline" type="button" onClick={() => setLoaded(undefined)}>
                  {t(($) => $.inline_run.try_again)}
                </button>
              </div>
            ) : undefined}
            onTranscriptPurged={() => setLoaded({ taskId: task.id, items: [] })}
          />
        ))}
    </>
  );
}

interface LiveTranscriptDialogProps {
  task: AgentTask;
  agentName: string;
  isLive: boolean;
  onOpenChange: (open: boolean) => void;
  finalFocus: boolean;
  headerSlot?: React.ReactNode;
}

/**
 * Live transcript view backed by the shared task-messages cache. Mounted only
 * while the dialog is open, so closed live rows hold no query subscription and
 * don't widen the baseline request volume.
 *
 * The cache observer is read-only (`enabled: false`): the WS `task:message`
 * handler is the live writer, and the backfill below is the only fetch here.
 * Keeping React Query from issuing its own refetch is deliberate — its result
 * would blind-replace the cache and could drop a seq that arrived mid-flight,
 * whereas the backfill merges by seq.
 */
const subscribeNone = () => () => {};
const offlineStatus = (): WSStatus => "offline";

function LiveTranscriptDialog({
  task,
  agentName,
  isLive,
  onOpenChange,
  finalFocus,
  headerSlot,
}: LiveTranscriptDialogProps) {
  const queryClient = useQueryClient();
  const ws = useOptionalWS?.() ?? null;
  const wsStatus = useSyncExternalStore(
    ws?.subscribeStatus ?? subscribeNone,
    ws?.getStatus ?? offlineStatus,
    offlineStatus,
  );
  const { data } = useQuery({
    ...taskMessagesOptions(task.id),
    enabled: false,
  });
  // The server sends an issue run's frames only to subscribed clients, so a
  // live issue run is subscribed to while this dialog shows it. Every
  // confirmed subscription backfills again, since frames written before it
  // were not sent here.
  const [subscriptions, setSubscriptions] = useState(0);
  useTaskMessageSubscription(
    isLive && task.issue_id ? task.id : null,
    () => setSubscriptions((n) => n + 1),
  );

  // Force a backfill on open, again when the task reaches a terminal state, and
  // on every confirmed subscription.
  // `taskMessagesOptions` is `staleTime: Infinity`, so a plain subscription
  // never refetches — a WS reconnect gap (or the final tail of messages a
  // completed issue task never re-broadcasts) would otherwise leave a hole.
  // The query's `structuralSharing` folds this response into whatever the
  // realtime stream has already written, so neither side loses a seq.
  useEffect(() => {
    if (!isTaskMessageTaskId(task.id)) return;
    let cancelled = false;
    api
      .listTaskMessages(task.id)
      .then((msgs) => {
        if (cancelled) return;
        queryClient.setQueryData<TaskMessagePayload[]>(
          chatKeys.taskMessages(task.id),
          msgs,
        );
      })
      .catch((err) => {
        console.error(err);
      });
    return () => {
      cancelled = true;
    };
  }, [task.id, isLive, subscriptions, queryClient]);

  // When the realtime socket is disconnected while watching a live run,
  // `subscribe_ack` and `task:message` cannot arrive. Poll the persisted
  // transcript periodically so the open dialog keeps advancing in steps.
  const pollDisconnected =
    isLive &&
    isTaskMessageTaskId(task.id) &&
    (wsStatus === "connecting" || wsStatus === "reconnecting");
  useEffect(() => {
    if (!pollDisconnected) return;
    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | null = null;
    let missedWhileHidden = false;

    const poll = async () => {
      if (cancelled) return;
      if (typeof document !== "undefined" && document.visibilityState === "hidden") {
        missedWhileHidden = true;
        return;
      }
      missedWhileHidden = false;
      try {
        const msgs = await api.listTaskMessages(task.id);
        if (!cancelled) {
          queryClient.setQueryData<TaskMessagePayload[]>(
            chatKeys.taskMessages(task.id),
            msgs,
          );
        }
      } catch (err) {
        console.error(err);
      }
      if (!cancelled) {
        timer = setTimeout(() => void poll(), ISSUE_REALTIME_FALLBACK_POLL_MS);
      }
    };

    const onVisibilityChange = () => {
      if (cancelled || document.visibilityState !== "visible") return;
      if (missedWhileHidden) {
        if (timer) {
          clearTimeout(timer);
          timer = null;
        }
        void poll();
      }
    };

    timer = setTimeout(() => void poll(), ISSUE_REALTIME_FALLBACK_POLL_MS);
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onVisibilityChange);
    }
    return () => {
      cancelled = true;
      if (timer) clearTimeout(timer);
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onVisibilityChange);
      }
    };
  }, [pollDisconnected, task.id, queryClient]);

  const items = useMemo(() => buildTimeline(data ?? []), [data]);

  return (
    <AgentTranscriptDialog
      open
      onOpenChange={onOpenChange}
      task={task}
      items={items}
      agentName={agentName}
      isLive={isLive}
      finalFocus={finalFocus}
      headerSlot={headerSlot}
    />
  );
}
