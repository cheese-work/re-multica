"use client";

import { type ReactNode, useMemo, useState } from "react";
import { useQueries, useQuery } from "@tanstack/react-query";
import { taskUsageOptions } from "@multica/core/agents";
import { runtimeOrderOptions } from "@multica/core/agents/runtime-order";
import { ApiError } from "@multica/core/api";
import { taskMessagesOptions, useTaskMessages } from "@multica/core/chat/queries";
import { useWorkspaceId } from "@multica/core/hooks";
import { issueDetailOptions, issueTasksOptions, issueTimelineOptions } from "@multica/core/issues/queries";
import { issueRouteRef, useWorkspacePaths } from "@multica/core/paths";
import type { Agent, AgentRuntime, AgentTask, Issue } from "@multica/core/types";
import { useActorName } from "@multica/core/workspace/hooks";
import { agentMcpServersOptions } from "@multica/core/workspace/queries";
import { Button } from "@multica/ui/components/ui/button";
import { Skeleton } from "@multica/ui/components/ui/skeleton";
import { useIsMobile } from "@multica/ui/hooks/use-mobile";
import { AlertCircle, Clock, type IconComponent, Plug } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { buildTimeline, type TimelineItem } from "../../common/task-transcript";
import { HiddenDetailsNotice } from "../../common/task-transcript/tool-details-hidden";
import { waterfallBarPosition } from "../../common/task-transcript/waterfall";
import { useViewingTimezone } from "../../common/use-viewing-timezone";
import { ReadonlyContent } from "../../editor/readonly-content";
import { useLocale, useT } from "../../i18n";
import { CollectionPageState } from "../../layout/collection-page";
import { OBJECT_PAGE_BODY, ObjectPage, ObjectPanelSection, ObjectProperty, ObjectSectionEmpty } from "../../layout/object-page";
import { AppLink } from "../../navigation";
import { ProviderLogo } from "../../runtimes/components/provider-logo";
import { useMinuteTick } from "../../runtimes/components/rate-limit-section";
import { buildRuntimeMachines } from "../../runtimes/components/runtime-machines";
import { SkillIcon } from "../../skills/lib/skill-icon";
import {
  handoffNotes,
  runChain,
  runSegments,
  timeAt,
  timelineRows,
  wasHandedOver,
  type HandoffNote,
  type RunSegment,
  type TimelineRow,
} from "../run-timeline";
import { formatDurationMs, taskStatusLabel } from "./tabs/activity-tab";

const LAYOUT_ID = "multica_agent_run_timeline_layout";
const COLUMNS = "grid grid-cols-[1rem_5.5rem_minmax(0,1fr)_2rem] gap-x-3 @2xl:grid-cols-[1rem_9.25rem_minmax(0,1fr)_4.5rem]";
/** Where on the axis the wide page prints the time. */
const TICKS = [0, 1 / 3, 2 / 3];

interface Props {
  agent: Agent;
  runtimes: AgentRuntime[];
  currentUserId: string | null;
  canEdit: boolean;
}

/** What one run used and when, across the machines it moved between. */
export function AgentRunTimeline({ runId, issueRef, ...props }: Props & { runId: string; issueRef: string }) {
  const { t } = useT("agents");
  const issue = useQuery({ ...issueDetailOptions(useWorkspaceId(), issueRef), enabled: !!issueRef });
  const runs = useQuery(issueTasksOptions(issue.data?.id ?? ""));
  const chain = useMemo(
    () => runChain((runs.data ?? []).filter((run) => run.agent_id === props.agent.id), runId),
    [runs.data, runId, props.agent.id],
  );
  if (issue.data && chain.length > 0) return <LoadedTimeline {...props} issue={issue.data} chain={chain} />;

  const error = issue.error ?? runs.error;
  let body = <TimelineSkeleton />;
  if (runs.data?.some(({ id, agent_id }) => id === runId && agent_id === props.agent.id)) {
    body = <CollectionPageState icon={Clock} title={t(($) => $.run_timeline.not_started)} />;
  } else if (error && !(error instanceof ApiError && (error.status === 403 || error.status === 404))) {
    body = <LoadFailed onRetry={() => void (issue.error ? issue : runs).refetch()} />;
  } else if (error || runs.data || !issueRef) {
    body = (
      <CollectionPageState
        icon={AlertCircle}
        title={t(($) => $.run_timeline.not_found)}
        description={t(($) => $.run_timeline.not_found_hint)}
      />
    );
  }
  return <TimelinePage agent={props.agent} issue={issue.data}>{body}</TimelinePage>;
}

function LoadedTimeline({ agent, runtimes, currentUserId, canEdit, issue, chain }: Props & { issue: Issue; chain: AgentTask[] }) {
  const { t } = useT("agents");
  const wsId = useWorkspaceId();
  const isMobile = useIsMobile();
  const locale = useLocale();
  const timeZone = useViewingTimezone();
  const { getActorName } = useActorName();
  const [showUnused, setShowUnused] = useState(false);
  const last = chain.at(-1)!;
  const live = last.status === "running";

  const lastLog = useTaskMessages(last, live, !last.transcript_purged_at);
  const earlierLogs = useQueries({
    queries: chain.slice(0, -1).map((run) => ({
      ...taskMessagesOptions(run.id),
      enabled: !run.transcript_purged_at,
      // A log another view cached while the run worked can lack its end.
      staleTime: 0,
    })),
  });
  const logs = [...earlierLogs, lastLog];
  const comments = useQuery(issueTimelineOptions(issue.id));
  const { data: servers = [] } = useQuery({ ...agentMcpServersOptions(agent.id), enabled: canEdit });
  const usage = useQuery({ ...taskUsageOptions(wsId, last.id), enabled: !live });
  const order = useQuery({ ...runtimeOrderOptions(wsId, agent.id), enabled: canEdit && live });

  const items = new Map<string, TimelineItem[]>(
    chain.map((run, index) => [run.id, run.transcript_purged_at ? [] : buildTimeline(logs[index]?.data ?? [])]),
  );
  // The clock ticks once a minute; a newer message moves it on.
  const now = Math.max(useMinuteTick(), Date.parse(items.get(last.id)?.at(-1)?.created_at ?? "") || 0);
  const segments = runSegments(chain, now);
  const rows = timelineRows(segments, items, {
    skills: agent.skills.filter(({ enabled }) => enabled !== false).map(({ name }) => name),
    servers: servers.filter(({ enabled }) => enabled !== false).map(({ name }) => name),
  });
  const duration = formatDurationMs(segments.reduce((sum, { startMs, endMs }) => sum + endMs - startMs, 0));

  const machines = new Map(
    buildRuntimeMachines(runtimes, { now, currentUserId }).flatMap((machine) =>
      machine.runtimes.map((runtime) => [runtime.id, { name: machine.title, provider: runtime.provider }] as const)),
  );
  const nameOf = (runtimeId: string) => machines.get(runtimeId)?.name ?? t(($) => $.runtime_order.unknown_runtime);
  const spansDays = new Date(segments[0]!.startMs).toDateString() !== new Date(segments.at(-1)!.endMs).toDateString();
  const clock = (time: number | string) =>
    new Date(time).toLocaleString(locale, {
      timeZone, hour: "2-digit", minute: "2-digit", ...(spansDays && { month: "short", day: "numeric" }),
    });

  const notes = handoffNotes(chain, comments.data ?? []);
  const notesLoaded = comments.data !== undefined;
  const handoffs = notesLoaded && notes.map((note) => (
    <Handoff key={note.run.id} note={note} time={clock(note.at)} machine={nameOf(note.run.runtime_id)} plain={isMobile} />
  ));
  const position = order.data?.entries.findIndex(({ runtime_id }) => runtime_id === last.runtime_id) ?? -1;
  const backup = order.data?.entries.find(({ blocked }, index) => index > position && !blocked);
  const model = live ? agent.model : [...new Set((usage.data ?? []).map((slice) => slice.model))].join(", ");

  const groups = [
    { title: t(($) => $.tabs.skills), icon: SkillIcon, rows: rows.skills },
    { title: t(($) => $.agent_map.tools), icon: Plug, rows: rows.servers },
  ];
  const all = [...rows.skills, ...rows.servers];
  const unused = all.filter(({ bars }) => bars.length === 0).length;
  const onlyUsed = isMobile && !showUnused;
  const cleared = chain.filter((run) => run.transcript_purged_at);
  const clearedText = (run: AgentTask) =>
    t(($) => $.transcript.purged_by, {
      name: getActorName("member", run.transcript_purged_by ?? ""),
      time: clock(run.transcript_purged_at!),
    });
  // Withheld details or a cleared log: a row with no call seen may still have been used.
  const incomplete = rows.hidden || cleared.length > 0;
  const failed = logs.find((log) => log.isError && !log.data);

  let chart: ReactNode;
  if (cleared.length === chain.length) {
    chart = <ObjectSectionEmpty icon={Clock} description={clearedText(last)} />;
  } else if (failed) {
    chart = <LoadFailed onRetry={() => logs.forEach((log) => log.isError && void log.refetch())} />;
  } else if (chain.some((run, index) => !run.transcript_purged_at && !logs[index]?.data)) {
    chart = <Skeleton className="h-40 w-full" />;
  } else {
    chart = (
      <>
        <div>
          <Axis segments={segments} live={live} compact={isMobile} clock={clock} machineOf={(run) => machines.get(run.runtime_id)} nameOf={nameOf} />
          <div className="relative border-t pb-2">
            <Dividers segments={segments} live={live} />
            {groups.map(({ rows: groupRows, ...group }) => {
              const shown = onlyUsed ? groupRows.filter(({ bars }) => bars.length > 0) : groupRows;
              return shown.length > 0 && <RowGroup key={group.title} {...group} rows={shown} live={live} incomplete={incomplete} />;
            })}
            {isMobile && unused > 0 && (
              <Button variant="link" size="sm" className={cn("relative ml-7 bg-background px-0 text-muted-foreground underline", TOUCH)} aria-expanded={showUnused} onClick={() => setShowUnused(!showUnused)}>
                {t(($) => (incomplete ? $.run_timeline.unrecorded : $.run_timeline.unused), { count: unused })}
              </Button>
            )}
          </div>
        </div>
        {all.length === 0 && !incomplete && <ObjectSectionEmpty icon={Plug} description={t(($) => $.run_timeline.empty)} />}
        {rows.hidden && <HiddenDetailsNotice />}
        {cleared.map((run) => <p key={run.id} className="text-caption text-muted-foreground">{clearedText(run)}</p>)}
      </>
    );
  }

  return (
    <TimelinePage
      agent={agent}
      issue={issue}
      panel={
        <div className="space-y-6 p-4">
          <ObjectPanelSection title={t(($) => $.run_timeline.this_run)}>
            <ObjectProperty label={t(($) => $.tab_body.activity.source_issue)}>{issue.identifier}</ObjectProperty>
            {model && <ObjectProperty label={t(($) => $.inspector.prop_model)}>{model}</ObjectProperty>}
            {live && agent.thinking_level && <ObjectProperty label={t(($) => $.inspector.prop_thinking)}>{agent.thinking_level}</ObjectProperty>}
            <ObjectProperty label={live ? t(($) => $.run_timeline.runs_on) : t(($) => $.run_timeline.ran_on)}>{nameOf(last.runtime_id)}</ObjectProperty>
            {backup && <ObjectProperty label={t(($) => $.runtime_order.where.next_backup)}>{nameOf(backup.runtime_id)}</ObjectProperty>}
          </ObjectPanelSection>
          {!isMobile && handoffs}
        </div>
      }
    >
      <div className={OBJECT_PAGE_BODY}>
        <div>
          <h1 className="text-title font-semibold">{issue.title}</h1>
          <p className="text-body text-muted-foreground">
            {live ? t(($) => $.run_timeline.so_far, { duration }) : `${taskStatusLabel(last.status, t)} · ${duration}`}
            {rows.current && ` ${t(($) => $.run_timeline.using, { name: rows.current })}`}
          </p>
        </div>
        <div className="space-y-4">{chart}</div>
        {isMobile && handoffs}
      </div>
    </TimelinePage>
  );
}

function TimelinePage({ agent, issue, panel, children }: { agent: Agent; issue?: Issue; panel?: ReactNode; children: ReactNode }) {
  const { t } = useT("agents");
  const paths = useWorkspacePaths();
  return (
    <ObjectPage
      type="agent"
      layoutId={LAYOUT_ID}
      segments={[{ href: paths.agents(), label: t(($) => $.page.title) }]}
      leaf={<AppLink href={paths.agentDetail(agent.id)} className="truncate hover:underline">{agent.name}</AppLink>}
      actions={
        issue && (
          <Button size="sm" variant="outline" className={TOUCH} render={<AppLink href={paths.issueDetail(issueRouteRef(issue))} />} nativeButton={false}>
            {t(($) => $.run_timeline.open_issue, { issue: issue.identifier })}
          </Button>
        )
      }
      panel={panel}
    >
      {children}
    </ObjectPage>
  );
}

/** A small button keeps a full touch target on a phone. */
const TOUCH = "max-md:min-h-11 max-md:min-w-11";

/** A live run leaves room on a wide page for what is still to come. */
const trackClass = (live: boolean) => cn("relative col-start-3 h-full", live && "@2xl:w-3/4");
const percent = (share: number) => `${share * 100}%`;

function Axis({ segments, live, compact, clock, machineOf, nameOf }: {
  segments: RunSegment[];
  live: boolean;
  compact: boolean;
  clock: (time: number) => string;
  machineOf: (run: AgentTask) => { provider: string } | undefined;
  nameOf: (runtimeId: string) => string;
}) {
  const { t } = useT("agents");
  const ticks = TICKS.map((at) => ({ at, label: clock(timeAt(segments, at)) }))
    .filter(({ label }, index, list) => label !== list[index - 1]?.label);
  const end = clock(segments.at(-1)!.endMs);
  return (
    <div className={COLUMNS}>
      <div className={trackClass(live)}>
        <div className="relative hidden h-6 text-caption tabular-nums text-muted-foreground @2xl:block" aria-hidden="true">
          {ticks.map(({ at, label }) => (at === 0 || label !== end) && (
            <span key={at} className="absolute whitespace-nowrap" style={{ left: percent(at) }}>{label}</span>
          ))}
          <span className={cn("absolute right-0 whitespace-nowrap", live && "translate-x-1/2 font-medium text-brand")}>
            {live ? t(($) => $.run_timeline.now) : end}
          </span>
        </div>
        <ol className="flex h-8">
          {segments.map(({ run, width }, index) => {
            const current = live && index === segments.length - 1;
            const machine = machineOf(run);
            const name = nameOf(run.runtime_id);
            const stillHere = compact && current;
            const label = compact
              ? current ? t(($) => $.run_timeline.current, { name }) : name
              : wasHandedOver(run, segments[index + 1]?.run) ? t(($) => $.run_timeline.drained, { name }) : name;
            return (
              <li key={run.id} style={{ width: percent(width) }} className={cn("px-0.5 first:pl-0 last:pr-0", stillHere ? "min-w-12" : "min-w-0")}>
                <span title={label} className={cn("flex h-7 items-center gap-2 rounded-md px-2 text-caption", current ? "bg-brand/15" : "bg-muted",
                  // On a phone the last name also takes the space above the counts.
                  compact && index === segments.length - 1 && "-mr-11")}>
                  {machine && !compact && <ProviderLogo provider={machine.provider} className="size-4 shrink-0" />}
                  <span className="truncate">{stillHere ? name : label}</span>
                  {stillHere && <span className="shrink-0 font-medium text-brand">{t(($) => $.run_timeline.now)}</span>}
                </span>
              </li>
            );
          })}
        </ol>
      </div>
    </div>
  );
}

/** One line where the work changed hands, and one at the present. */
function Dividers({ segments, live }: { segments: RunSegment[]; live: boolean }) {
  return (
    <div className={cn(COLUMNS, "pointer-events-none absolute inset-0")} aria-hidden="true">
      <div className={trackClass(live)}>
        {segments.slice(1).map(({ run, left }) => (
          <span key={run.id} className="absolute inset-y-0 w-px bg-muted-foreground" style={{ left: percent(left) }} />
        ))}
        {live && <span className="absolute inset-y-0 right-0 w-px bg-brand" />}
      </div>
    </div>
  );
}

function RowGroup({ title, icon: Icon, rows, live, incomplete }: {
  title: string;
  icon: IconComponent;
  rows: TimelineRow[];
  live: boolean;
  incomplete: boolean;
}) {
  return (
    <section aria-label={title}>
      <h2 className="flex h-9 items-end pb-1 pl-7 text-caption text-muted-foreground">{title}</h2>
      <ul>
        {rows.map(({ key, name, bars }) => (
          <li key={key} className={cn(COLUMNS, "h-9 items-center text-body", bars.length === 0 && "text-muted-foreground")}>
            <Icon className="size-4 text-muted-foreground" aria-hidden="true" />
            <span className="truncate" title={name}>{name}</span>
            <div className={trackClass(live)} aria-hidden="true">
              {bars.map(({ start, width }, index) => (
                <span
                  key={index}
                  data-testid="timeline-bar"
                  className="absolute top-2.5 h-4 rounded-xs bg-brand"
                  style={waterfallBarPosition({ startMs: start, durationMs: width }, 1)}
                />
              ))}
            </div>
            <span className="col-start-4 text-right text-caption tabular-nums text-muted-foreground">
              {bars.length === 0 && incomplete ? "—" : bars.length}
            </span>
          </li>
        ))}
      </ul>
    </section>
  );
}

function Handoff({ note, time, machine, plain }: { note: HandoffNote; time: string; machine: string; plain: boolean }) {
  const { t } = useT("agents");
  const title = t(($) => $.run_timeline.handoff, { time });
  const body = note.content === null
    ? <p className="text-label text-muted-foreground">{t(($) => $.run_timeline.no_note, { name: machine })}</p>
    : <ReadonlyContent content={note.content} />;
  return plain
    ? <section><h2 className="mb-1 text-body font-semibold">{title}</h2>{body}</section>
    : <ObjectPanelSection title={title}>{body}</ObjectPanelSection>;
}

function LoadFailed({ onRetry }: { onRetry: () => void }) {
  const { t } = useT("agents");
  return (
    <CollectionPageState
      role="alert"
      tone="destructive"
      icon={AlertCircle}
      title={t(($) => $.run_timeline.load_failed)}
      actions={<Button size="sm" variant="outline" className={TOUCH} onClick={onRetry}>{t(($) => $.detail.try_again)}</Button>}
    />
  );
}

function TimelineSkeleton() {
  return (
    <div className={OBJECT_PAGE_BODY} aria-hidden="true">
      <Skeleton className="h-7 w-64" />
      <Skeleton className="h-40 w-full" />
    </div>
  );
}
