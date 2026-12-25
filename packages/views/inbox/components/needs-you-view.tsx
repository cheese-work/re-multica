"use client";

import { useQuery } from "@tanstack/react-query";
import { useWorkspaceId } from "@multica/core/hooks";
import { needsYouOptions, useInboxUnreadCount } from "@multica/core/inbox/queries";
import { issueRouteRef, useWorkspacePaths } from "@multica/core/paths";
import type { NeedsYouItem } from "@multica/core/types";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import { Skeleton } from "@multica/ui/components/ui/skeleton";
import { useIsCompact } from "@multica/ui/hooks/use-mobile";
import { useT } from "../../i18n";
import { useAppShell } from "../../layout/app-shell-context";
import { CollapsedNavTrigger, PageHeader } from "../../layout/page-header";
import { PanelHeader } from "../../layout/panel-nav";
import { AppLink, useNavigation } from "../../navigation";
import { InboxTabs } from "./inbox-tabs";
import { inboxTabHref } from "./inbox-view";
import { useSnoozedInboxRows } from "./use-inbox-tab-rows";

const shortSha = (sha: string | null) => sha?.slice(0, 7) ?? "";

/** Gates under their parent issue (or their own issue), in the server's oldest-first order. */
function groupByParent(items: NeedsYouItem[]) {
  const groups = new Map<string, { id: string; identifier: string; title: string; items: NeedsYouItem[] }>();
  for (const item of items) {
    const id = item.parent_issue_id ?? item.issue_id;
    let group = groups.get(id);
    if (!group) {
      group = {
        id,
        identifier: item.parent_identifier ?? item.identifier,
        title: item.parent_title ?? item.issue_title,
        items: [],
      };
      groups.set(id, group);
    }
    group.items.push(item);
  }
  return [...groups.values()];
}

function Gate({ item, compact }: { item: NeedsYouItem; compact?: boolean }) {
  const { t } = useT("inbox");
  const paths = useWorkspacePaths();
  const review = item.kind === "review";
  const href = paths.issueDetail(issueRouteRef({ id: item.issue_id, identifier: item.identifier }));
  return (
    <li className="flex min-w-0 flex-col gap-1 py-2">
      <div className="flex flex-wrap items-center gap-1.5">
        <Badge size="sm" variant={item.stale ? "warning" : review ? "success" : "info"}>
          {t(($) => (!review ? $.needs_you.answer_question : item.stale ? $.needs_you.review_stale : $.needs_you.review_passed))}
        </Badge>
        {review && (
          <Badge size="sm" variant="outline">
            {item.reviewer_lab
              ? t(($) => $.needs_you.lab, { lab: item.reviewer_lab })
              : t(($) => $.needs_you.lab_unknown)}
          </Badge>
        )}
      </div>
      <AppLink
        href={item.kind === "question" ? `${href}#comment-${item.id}` : href}
        className="min-w-0 rounded-sm hover:underline"
      >
        <span className="text-muted-foreground">{item.identifier}</span> {item.issue_title}
        {!compact && <span className="block truncate text-caption text-muted-foreground">{item.summary}</span>}
      </AppLink>
      {review && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-caption text-muted-foreground">
          <span className="font-mono">{t(($) => $.needs_you.reviewed_at, { sha: shortSha(item.reviewed_sha) })}</span>
          {item.stale && (
            <span className="font-mono text-warning">{t(($) => $.needs_you.head_now, { sha: shortSha(item.head_sha) })}</span>
          )}
          {item.evidence_url && (
            <a href={item.evidence_url} target="_blank" rel="noreferrer" className="underline">
              {t(($) => $.needs_you.evidence)}
            </a>
          )}
        </div>
      )}
    </li>
  );
}

export function NeedsYouList({ compact }: { compact?: boolean }) {
  const { t } = useT("inbox");
  const wsId = useWorkspaceId();
  const paths = useWorkspacePaths();
  const { data, isError, refetch } = useQuery(needsYouOptions(wsId));

  if (isError)
    return (
      <div role="alert" className="flex flex-col items-start gap-2 p-3 text-muted-foreground">
        {t(($) => $.needs_you.error)}
        <Button size="sm" variant="outline" onClick={() => void refetch()}>
          {t(($) => $.needs_you.retry)}
        </Button>
      </div>
    );
  if (!data) return <Skeleton className="m-3 h-16" />;
  if (data.length === 0) return <p className="p-3 text-muted-foreground">{t(($) => $.needs_you.empty)}</p>;

  return (
    <div className="flex flex-col gap-4 p-3">
      {groupByParent(data).map((group) => (
        <section key={group.id} className="min-w-0">
          <h2 className="truncate font-semibold">
            <AppLink href={paths.issueDetail(issueRouteRef({ id: group.id, identifier: group.identifier }))}>
              {group.identifier} {group.title}
            </AppLink>
          </h2>
          <ul className="divide-y divide-border">
            {group.items.map((item) => (
              <Gate key={`${item.kind}:${item.id}`} item={item} compact={compact} />
            ))}
          </ul>
        </section>
      ))}
    </div>
  );
}

/** The Inbox page on its Needs you tab. */
export function NeedsYouPage() {
  const { t } = useT("inbox");
  const wsId = useWorkspaceId();
  const paths = useWorkspacePaths();
  const { replace } = useNavigation();
  const isCompact = useIsCompact();
  const v1Enabled = useAppShell()?.v1Enabled ?? false;
  const unread = useInboxUnreadCount(wsId);
  const snoozed = useSnoozedInboxRows(wsId, isCompact || v1Enabled);

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {isCompact || v1Enabled ? (
        <PanelHeader
          as="h1"
          leading={<CollapsedNavTrigger />}
          title={
            <InboxTabs
              tab="needs-you"
              onSelect={(next) => replace(inboxTabHref(paths, next))}
              unread={v1Enabled ? undefined : unread}
              snoozed={snoozed.rows.length}
              size={isCompact ? "page" : "section"}
              inboxLabel={v1Enabled ? t(($) => $.list.needs_me_title) : undefined}
              className="text-body font-medium"
            />
          }
        />
      ) : (
        <PageHeader>
          <h1 className="text-body font-semibold">{t(($) => $.needs_you.title)}</h1>
        </PageHeader>
      )}
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto w-full max-w-3xl">
          <NeedsYouList />
        </div>
      </div>
    </div>
  );
}
