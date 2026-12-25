"use client";

// Loads what `liveStateOf` needs for one map: the linked issues in one call, the
// three lists the app already keeps, and pull requests for issues in review.
import { useCallback, useEffect, useMemo, useState } from "react";
import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { agentTaskSnapshotOptions } from "@multica/core/agents/queries";
import { api } from "@multica/core/api";
import { linksOf, type MapComponent } from "@multica/core/docs/component-map";
import { issuesToCheck, liveStateOf, type LiveState } from "@multica/core/docs/component-map-live";
import { issuePullRequestsOptions, issuePullRequestSummariesOptions } from "@multica/core/github/queries";
import { useWorkspaceId } from "@multica/core/hooks";
import { inboxListOptions } from "@multica/core/inbox/queries";
import { issueKeys } from "@multica/core/issues/queries";
import { useWSEvent } from "@multica/core/realtime";
import type { CommentCreatedPayload, IssueUpdatedPayload } from "@multica/core/types";

export interface LiveMap {
  /** By component id. A component with nothing to say has no entry. */
  states: ReadonlyMap<string, LiveState>;
  /** A request failed: `stale` if older data still covers it, else `partial`. */
  failure: "stale" | "partial" | null;
  /** When the shown states were read, or null while there are none to show. */
  readAt: number | null;
  retry: () => void;
}

/** The clock for "in review for two days", which no event announces. */
function useNow() {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 60_000);
    return () => clearInterval(timer);
  }, []);
  return now;
}

export function useLiveMap(components: MapComponent[]): LiveMap {
  const wsId = useWorkspaceId();
  const client = useQueryClient();
  const linked = useMemo(
    () => new Map(components.map((c) => [c.id, linksOf(c.links).issues.map((link) => link.id.toLowerCase())])),
    [components],
  );
  const ids = useMemo(() => [...new Set([...linked.values()].flat())].sort(), [linked]);
  const enabled = ids.length > 0;
  const issuesKey = useMemo(() => [...issueKeys.all(wsId), "component-map", ids], [wsId, ids]);

  const issues = useQuery({
    queryKey: issuesKey,
    // ponytail: one page. A map links tens of issues; page this past 100.
    queryFn: () => api.listIssues({ ids, limit: 100 }),
    enabled,
    staleTime: 30_000,
  });
  const inbox = useQuery({ ...inboxListOptions(wsId), enabled });
  const tasks = useQuery({ ...agentTaskSnapshotOptions(wsId), enabled });
  const summaries = useQuery({ ...issuePullRequestSummariesOptions(wsId), enabled });
  const toCheck = issuesToCheck(issues.data?.issues ?? [], summaries.data ?? {});
  const pulls = useQueries({ queries: toCheck.map((id) => issuePullRequestsOptions(id)) });

  // Issue events patch the app's own lists, not this one.
  const refresh = useCallback(
    (issueId: string) => {
      if (ids.includes(issueId)) void client.invalidateQueries({ queryKey: issuesKey });
    },
    [client, ids, issuesKey],
  );
  useWSEvent("issue:updated", useCallback((p: unknown) => refresh((p as IssueUpdatedPayload).issue.id), [refresh]));
  useWSEvent("comment:created", useCallback((p: unknown) => refresh((p as CommentCreatedPayload).comment.issue_id), [refresh]));

  const now = useNow();
  const states = new Map<string, LiveState>();
  // Without the runs a busy issue looks idle, so wait for both and for the
  // first answer of the other two.
  const ready = !inbox.isPending && !summaries.isPending && issues.data && tasks.data;
  if (ready) {
    const facts = {
      issues: new Map(issues.data.issues.map((issue) => [issue.id, issue])),
      inbox: inbox.data ?? [],
      tasks: tasks.data,
      pullRequests: new Map(toCheck.map((id, i) => [id, pulls[i]?.data?.pull_requests ?? []])),
      now,
    };
    for (const [componentId, issueIds] of linked) {
      const state = liveStateOf(issueIds, facts);
      if (state) states.set(componentId, state);
    }
  }

  const all = [issues, inbox, tasks, summaries, ...pulls];
  const broken = all.filter((query) => query.isError);
  const read = all.flatMap((query) => (query.dataUpdatedAt ? [query.dataUpdatedAt] : []));
  return {
    states,
    failure: broken.length === 0 ? null : ready && broken.every((query) => query.data !== undefined) ? "stale" : "partial",
    readAt: ready && read.length > 0 ? Math.min(...read) : null,
    retry: () => broken.forEach((query) => void query.refetch()),
  };
}
