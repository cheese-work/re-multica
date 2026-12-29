"use client";

import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@multica/core/api";
import type { WorkspacePullRequest } from "@multica/core/api/schemas";
import { useWorkspaceId } from "@multica/core/hooks";
import { deriveChecksStatus, workspacePullRequestsOptions } from "@multica/core/github";
import { useWorkspacePaths, issueRouteRef } from "@multica/core/paths";
import { Avatar, AvatarFallback, AvatarImage } from "@multica/ui/components/ui/avatar";
import { Button } from "@multica/ui/components/ui/button";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@multica/ui/components/ui/sheet";
import { Ban, CheckCircle2, ChevronDown, CircleDot, ExternalLink, GitPullRequest } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { useT, useTimeAgo } from "../i18n";
import { PULL_REQUEST_STATE_ICON } from "../issues/components/pull-request-chips";
import { CollectionPageHeader, CollectionPageState } from "../layout/collection-page";
import { AppLink } from "../navigation";

const segments = ["open", "queued", "dequeued", "merged"] as const;
type Segment = (typeof segments)[number];

const groups = [
  { label: "needs_attention", icon: Ban, color: "text-destructive" },
  { label: "in_progress", icon: CircleDot, color: "text-warning" },
  { label: "merged", icon: CheckCircle2, color: "text-info" },
] as const;

function prState(pr: WorkspacePullRequest) {
  if (pr.state === "merged") return "merged";
  if (pr.state === "closed") return "closed";
  if (pr.queue_state === "queued") return "queued";
  if (pr.queue_state === "dequeued") return "dequeued";
  return pr.state === "draft" ? "draft" : "open";
}

function prChecks(pr: WorkspacePullRequest) {
  return deriveChecksStatus(pr).kind;
}

function groupIndex(pr: WorkspacePullRequest) {
  const state = prState(pr);
  if (state === "merged") return 2;
  const attention = state === "dequeued" || prChecks(pr) === "failed" ||
    pr.review_decision === "changes_requested";
  return attention ? 0 : 1;
}

function matchesSegment(pr: WorkspacePullRequest, segment: Segment | null) {
  if (segment === "open") return pr.state === "open" || pr.state === "draft";
  return segment === null || prState(pr) === segment;
}

export function PullRequestsPage() {
  const wsId = useWorkspaceId();
  return <WorkspacePullRequests key={wsId} wsId={wsId} />;
}

function WorkspacePullRequests({ wsId }: { wsId: string }) {
  const { t } = useT("layout");
  const paths = useWorkspacePaths();
  const timeAgo = useTimeAgo();
  const query = useQuery(workspacePullRequestsOptions(wsId));
  const [projectId, setProjectId] = useState<string | null>(null);
  const [segment, setSegment] = useState<Segment | null>(null);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const denied = query.error instanceof ApiError && [401, 403, 404].includes(query.error.status);
  const links = denied ? [] : (query.data ?? []).filter((pr) => pr.state !== "closed");
  const projects = new Map(links.map((pr) => [pr.project_id, pr.project_name || t(($) => $.panels.work.no_project)]));
  const project = projectId !== null && projects.has(projectId) ? projectId : null;
  const unique = new Map<string, WorkspacePullRequest>();
  for (const pr of links) {
    if ((project === null || pr.project_id === project) && matchesSegment(pr, segment) && !unique.has(pr.id)) {
      unique.set(pr.id, pr);
    }
  }
  const selected = selectedId ? unique.get(selectedId) : undefined;
  const prs = Array.from(unique.values());
  const stale = query.isRefetchError || prs.some((pr) => pr.snapshot_stale);
  const issueHref = (pr: WorkspacePullRequest) => paths.issueDetail(issueRouteRef({ id: pr.issue_id, identifier: pr.issue_identifier }));

  return (
    <div className="flex h-full min-h-0 flex-col">
      <CollectionPageHeader icon={GitPullRequest} title={t(($) => $.nav.pull_requests)} />
      {denied || query.isLoadingError ? (
        <CollectionPageState
          icon={denied ? Ban : GitPullRequest}
          title={denied ? t(($) => $.pr_page.denied) : t(($) => $.pr_page.load_failed)}
          role="alert"
          actions={denied ? (
            <AppLink href={paths.issues()} className="underline">{t(($) => $.pr_page.back_to_issues)}</AppLink>
          ) : (
            <Button onClick={() => void query.refetch()}>{t(($) => $.pr_page.retry)}</Button>
          )}
        />
      ) : query.isPending ? (
        <CollectionPageState icon={GitPullRequest} title={t(($) => $.pr_page.loading)} role="status" />
      ) : (
        <div className="flex-1 overflow-auto px-4 pb-6 pt-3 md:px-6">
          <div className="mb-3 flex flex-wrap items-center gap-1">
            <select
              aria-label={t(($) => $.tab.project)}
              value={project === null ? "all" : project}
              onChange={(event) => setProjectId(event.target.value === "all" ? null : event.target.value)}
              className="min-h-11 max-w-full rounded-md bg-background px-2 text-label text-foreground md:min-h-8"
            >
              <option value="all">{t(($) => $.v1.all_projects)}</option>
              {Array.from(projects, ([id, name]) => <option key={id} value={id}>{name}</option>)}
            </select>
            {segment && <Button size="sm" variant="ghost" className="max-md:min-h-11" onClick={() => setSegment(null)}>{t(($) => $.pr_page.all_states)}</Button>}
            {segments.map((item) => (
              <Button
                key={t(($) => $.pr_page.state[item])}
                size="sm"
                variant={segment === item ? "secondary" : "ghost"}
                aria-pressed={segment === item}
                className="max-md:min-h-11"
                onClick={() => setSegment(item)}
              >
                {t(($) => $.pr_page.state[item])}
              </Button>
            ))}
          </div>
          {stale && (
            <div role="status" className="mb-3 flex items-center gap-2 text-label text-warning">
              {t(($) => $.pr_page.stale)}
              <Button variant="ghost" size="sm" disabled={query.isFetching} onClick={() => void query.refetch()}>{t(($) => $.pr_page.refresh)}</Button>
            </div>
          )}
          {!prs.length && (
            <CollectionPageState
              icon={GitPullRequest}
              title={links.length ? t(($) => $.pr_page.filtered_empty) : t(($) => $.pr_page.empty)}
              description={links.length ? undefined : t(($) => $.pr_page.empty_description)}
              size="compact"
              actions={links.length ? (
                <Button onClick={() => { setProjectId(null); setSegment(null); }}>{t(($) => $.pr_page.clear_filters)}</Button>
              ) : (
                <AppLink href={paths.issues()} className="underline">{t(($) => $.pr_page.open_issues)}</AppLink>
              )}
            />
          )}
          {groups.map(({ label, icon: GroupIcon, color }, index) => {
            const rows = prs.filter((pr) => groupIndex(pr) === index);
            if (!rows.length) return null;
            return (
              <details key={label} open className="group mb-4">
                <summary className="flex min-h-11 cursor-pointer list-none items-center gap-2 rounded-md bg-muted px-3 text-label md:min-h-8">
                  <ChevronDown className="size-3 -rotate-90 group-open:rotate-0" aria-hidden />
                  <GroupIcon className={cn("size-4", color)} aria-hidden />
                  {t(($) => $.pr_page.group[label])} <span className="text-muted-foreground">{rows.length}</span>
                </summary>
                <ul aria-label={t(($) => $.pr_page.group[label])}>
                  {rows.map((pr) => {
                    const state = Object.hasOwn(PULL_REQUEST_STATE_ICON, pr.state)
                      ? PULL_REQUEST_STATE_ICON[pr.state as keyof typeof PULL_REQUEST_STATE_ICON]
                      : PULL_REQUEST_STATE_ICON.open;
                    const StatusIcon = state.icon;
                    return (
                      <li key={pr.id} className="rounded-md px-2 hover:bg-muted/50">
                        <div className="grid w-full min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 lg:grid-cols-[minmax(0,1fr)_4rem_7rem_5.5rem_9rem_5rem_4.5rem]">
                          <button
                            type="button"
                            className="flex min-h-11 min-w-0 items-center gap-2 text-start text-label md:min-h-9"
                            onClick={(event) => {
                              trigger.current = event.currentTarget;
                              setSelectedId(pr.id);
                            }}
                            aria-haspopup="dialog"
                          >
                            <StatusIcon className={cn("size-4 shrink-0", pr.queue_state === "dequeued" ? "text-destructive" : state.className)} aria-hidden />
                            <span className="truncate">#{pr.number} {pr.title}</span>
                          </button>
                          <AppLink href={issueHref(pr)} className="hidden truncate text-caption text-muted-foreground hover:underline lg:block">
                            {pr.issue_identifier}
                          </AppLink>
                          <span className="hidden truncate text-caption text-muted-foreground lg:block">{pr.project_name}</span>
                          <span className="hidden truncate text-caption lg:block">{t(($) => $.pr_page.checks[prChecks(pr)])}</span>
                          <span className="hidden truncate text-caption lg:block">{pr.review_decision ? t(($) => $.pr_page.review[pr.review_decision!]) : "—"}</span>
                          <span className="text-caption text-muted-foreground">{t(($) => $.pr_page.state[prState(pr)])}</span>
                          <span className="hidden items-center gap-1 text-caption text-muted-foreground lg:flex">
                            {pr.author_login && (
                              <Avatar className="size-5" title={pr.author_login}>
                                <AvatarImage src={pr.author_avatar_url ?? undefined} alt={pr.author_login} />
                                <AvatarFallback>{pr.author_login.slice(0, 2).toUpperCase()}</AvatarFallback>
                              </Avatar>
                            )}
                            <time className="truncate" dateTime={pr.pr_created_at}>{timeAgo(pr.pr_created_at)}</time>
                          </span>
                        </div>
                        <div className="flex min-w-0 flex-wrap gap-x-3 pb-2 ps-6 text-caption text-muted-foreground lg:hidden">
                          <AppLink href={issueHref(pr)} className="hover:underline">{pr.issue_identifier}</AppLink>
                          <span className="truncate">{pr.project_name}</span>
                          <span>{t(($) => $.pr_page.checks[prChecks(pr)])}</span>
                          {pr.review_decision && <span>{t(($) => $.pr_page.review[pr.review_decision!])}</span>}
                        </div>
                      </li>
                    );
                  })}
                </ul>
              </details>
            );
          })}
          {prs.length > 0 && (
            <p className="text-caption text-muted-foreground">
              {t(($) => $.pr_page.summary, { count: prs.length, time: timeAgo(new Date(query.dataUpdatedAt).toISOString()) })}
            </p>
          )}
        </div>
      )}
      <Sheet open={!!selected} onOpenChange={(open) => { if (!open) setSelectedId(null); }}>
        {selected && (
          <SheetContent side="right" className="overflow-auto data-[side=right]:w-full data-[side=right]:sm:max-w-md" finalFocus={trigger}>
            <SheetHeader className="border-b border-border pe-12">
              <SheetTitle>#{selected.number} {selected.title}</SheetTitle>
              <SheetDescription>{selected.repo_owner}/{selected.repo_name}</SheetDescription>
            </SheetHeader>
            <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-3 px-4">
              <dt className="text-muted-foreground">{t(($) => $.pr_page.state_label)}</dt><dd>{t(($) => $.pr_page.state[prState(selected)])}</dd>
              {selected.dequeue_reason && (
                <><dt className="text-muted-foreground">{t(($) => $.pr_page.dequeue_reason)}</dt><dd className="break-words">{selected.dequeue_reason}</dd></>
              )}
              <dt className="text-muted-foreground">{t(($) => $.pr_page.ci)}</dt><dd>{t(($) => $.pr_page.checks[prChecks(selected)])}</dd>
              <dt className="text-muted-foreground">{t(($) => $.pr_page.review_label)}</dt><dd>{selected.review_decision ? t(($) => $.pr_page.review[selected.review_decision!]) : "—"}</dd>
              {selected.branch && <><dt className="text-muted-foreground">{t(($) => $.pr_page.branch)}</dt><dd className="break-words">{selected.branch}</dd></>}
              {selected.author_login && <><dt className="text-muted-foreground">{t(($) => $.pr_page.author)}</dt><dd>{selected.author_login}</dd></>}
              <dt className="text-muted-foreground">{t(($) => $.pr_page.linked_issues)}</dt>
              <dd className="flex flex-col items-start">
                {links.filter((pr) => pr.id === selected.id).map((pr) => (
                  <AppLink key={pr.issue_id} href={issueHref(pr)} className="hover:underline">
                    {pr.issue_identifier}{pr.project_name && " · " + pr.project_name}
                  </AppLink>
                ))}
              </dd>
            </dl>
            {/^(https?):\/\//i.test(selected.html_url) && (
              <a className="mx-4 flex min-h-11 items-center gap-2 self-start underline" href={selected.html_url} target="_blank" rel="noreferrer">
                {selected.provider === "github" ? t(($) => $.pr_page.open_github) : t(($) => $.pr_page.open_repository)} <ExternalLink className="size-3" aria-hidden />
              </a>
            )}
          </SheetContent>
        )}
      </Sheet>
    </div>
  );
}
