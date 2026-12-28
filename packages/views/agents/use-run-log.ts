"use client";

import { useQueries } from "@tanstack/react-query";
import { taskMessagesOptions, useTaskMessages } from "@multica/core/chat/queries";
import type { AgentTask } from "@multica/core/types";
import { buildTimeline, type TimelineItem } from "../common/task-transcript";
import { useMinuteTick } from "../runtimes/components/rate-limit-section";
import { runSegments, timelineRows } from "./run-timeline";

/**
 * What the runs of one piece of work used, kept up to date while the last one
 * works. The timeline and the agent map both read it, so their counts agree.
 */
export function useRunLog(chain: AgentTask[], assigned: { skills: string[]; servers: string[] }) {
  const last = chain.at(-1);
  const live = last?.status === "running";
  const lastLog = useTaskMessages(last ?? { id: "", completed_at: null }, live, !!last && !last.transcript_purged_at);
  const earlierLogs = useQueries({
    queries: chain.slice(0, -1).map((run) => ({
      ...taskMessagesOptions(run.id),
      enabled: !run.transcript_purged_at,
      // A log another view cached while the run worked can lack its end.
      staleTime: 0,
    })),
  });
  const logs = [...earlierLogs, lastLog];

  const items = new Map<string, TimelineItem[]>(
    chain.map((run, index) => [run.id, run.transcript_purged_at ? [] : buildTimeline(logs[index]?.data ?? [])]),
  );
  // The clock ticks once a minute; a newer message moves it on.
  const now = Math.max(useMinuteTick(), Date.parse(items.get(last?.id ?? "")?.at(-1)?.created_at ?? "") || 0);
  const segments = runSegments(chain, now);
  return {
    live,
    now,
    segments,
    rows: timelineRows(segments, items, assigned),
    durationMs: segments.reduce((sum, { startMs, endMs }) => sum + endMs - startMs, 0),
    failed: logs.some((log) => log.isError && !log.data),
    loaded: chain.every((run, index) => !!run.transcript_purged_at || !!logs[index]?.data),
    retry: () => logs.forEach((log) => log.isError && void log.refetch()),
  };
}
