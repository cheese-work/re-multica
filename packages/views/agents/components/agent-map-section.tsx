"use client";

import { type ComponentProps, useContext, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { type AgentAvailability, agentTaskSnapshotOptions, providerSupportsMcpConfig } from "@multica/core/agents";
import { agentToolUseOptions } from "@multica/core/agents/tool-use";
import { useWorkspaceId } from "@multica/core/hooks";
import { issueDetailOptions, issueTasksOptions } from "@multica/core/issues/queries";
import { issueRouteRef, useWorkspacePaths } from "@multica/core/paths";
import type { Agent } from "@multica/core/types";
import { agentMcpServersOptions } from "@multica/core/workspace/queries";
import { Button } from "@multica/ui/components/ui/button";
import { type IconComponent, Lock, Plug, Plus } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";
import { ObjectPanelShownContext, ObjectSection } from "../../layout/object-page";
import { AppLink } from "../../navigation";
import { SkillIcon } from "../../skills/lib/skill-icon";
import { availabilityConfig } from "../presence";
import { runChain, runTimelineSearch, slugOf, type TimelineAssignments, type TimelineRow } from "../run-timeline";
import { useRunLog } from "../use-run-log";
import { useListedOrder } from "./agent-runtime-place";
import { AgentSkillsSection } from "./agent-skills-section";
import { SkillAddDialog } from "./skill-add-dialog";
import { formatDurationMs } from "./tabs/activity-tab";

/** Rows per side. The rest is one click away, behind `onManage…`. */
const MAX_ROWS = 8;
/** Has to match the `h-8` of a row, so that each line meets its row. */
const ROW_HEIGHT = 32;
const LINE_WIDTH = 48;

/** `uses` is null while the use is unknown. It counts runs, or the calls of a live run. */
type Item = { key: string; name: string; paused: boolean; restricted?: boolean; uses: number | null; now?: boolean };

/** Swaps the counts for those of a live run, and adds what else it used. */
function liveItems(items: Item[], rows: TimelineRow[], hidden: boolean, assignedOnly = false): Item[] {
  const left = new Map(rows.map((row) => [row.key, row]));
  const listed = items.map((item) => {
    const key = slugOf(item.name);
    const row = left.get(key);
    if (assignedOnly && !row) return { ...item, uses: null };
    left.delete(key);
    const uses = row?.bars.length || (hidden ? null : 0);
    return { ...item, paused: item.paused && !uses, uses, now: row?.now };
  });
  return [
    ...listed,
    ...[...left.values()].map(({ key, name, bars, now }) => ({ key: `name:${key}`, name, paused: false, uses: bars.length, now })),
  ];
}

/** The agent's newest running issue run, with the runs it took over from. */
function useLiveRun(agent: Agent, assigned: TimelineAssignments) {
  const wsId = useWorkspaceId();
  const { data: tasks } = useQuery(agentTaskSnapshotOptions(wsId));
  const run = (tasks ?? [])
    .filter((task) => task.agent_id === agent.id && task.status === "running" && !!task.issue_id && !!task.started_at)
    .sort((a, b) => Date.parse(b.started_at!) - Date.parse(a.started_at!))[0];
  const { data: issueRuns } = useQuery(issueTasksOptions(run?.issue_id ?? ""));
  const { data: issue } = useQuery({ ...issueDetailOptions(wsId, run?.issue_id ?? ""), enabled: !!run });
  const chain = useMemo(() => (run ? runChain(issueRuns ?? [], run.id) : []), [issueRuns, run]);
  const log = useRunLog(chain, assigned);
  // Without its whole log the map keeps the counts of the finished runs.
  const partial = chain.some((part) => part.transcript_purged_at);
  return run && log.live && log.loaded && !partial ? { ...log, run, issue } : null;
}

/** The map is for people who can change what it shows. */
export const hasAgentMap = (agent: Agent, canEdit: boolean) => canEdit && !agent.archived_at;

/** The map lists the skills too, so their own section shows only without it. */
export function SkillsSectionWithoutMap(props: ComponentProps<typeof AgentSkillsSection>) {
  return hasAgentMap(props.agent, props.canEdit) ? null : <AgentSkillsSection {...props} />;
}

/** Skills on the left, the agent in the middle, tools on the right. */
export function AgentMapSection({
  agent,
  provider,
  availability,
  onManageSkills,
  onManageTools,
}: {
  agent: Agent;
  /** Missing while the agent has no runtime. */
  provider?: string;
  availability: AgentAvailability;
  onManageSkills: () => void;
  onManageTools: () => void;
}) {
  const { t } = useT("agents");
  const paths = useWorkspacePaths();
  const { data: use, isError, isPending } = useQuery(agentToolUseOptions(useWorkspaceId(), agent.id));
  const { data: assigned = [] } = useQuery(agentMcpServersOptions(agent.id));
  const [adding, setAdding] = useState(false);
  // The properties panel lists the model too, so only one of the two shows it.
  const panelShown = useContext(ObjectPanelShownContext);
  const order = useListedOrder(agent);

  // The assignments come from their own lists, so a failed count hides no row.
  const finished = use?.runs ?? 0;
  const runsOf = (list: { id: string; runs: number }[] | undefined, id: string) =>
    finished > 0 ? (list?.find((item) => item.id === id)?.runs ?? null) : null;
  const assignedSkills = agent.skills.map(({ id, name, enabled, restricted }): Item =>
    ({ key: id, name, restricted, paused: enabled === false, uses: restricted ? null : runsOf(use?.skills, id) }));
  const assignedTools = [
    ...assigned.map(({ id, name, enabled }): Item =>
      ({ key: id, name, paused: enabled === false, uses: runsOf(use?.servers, id) })),
    ...(use?.servers ?? [])
      .filter((server) => !server.id && !assigned.some(({ name }) => name === server.name))
      .map(({ name, runs }): Item => ({ key: `name:${name}`, name, paused: false, uses: runs })),
  ];
  // The tool-use response lists readable assignments even before the first completed run.
  const readableSkills = new Map((isError ? [] : use?.skills ?? []).map(({ id, name }) => [id, name]));
  const liveSkillNames = assignedSkills.filter((item) => {
    if (item.paused || item.restricted || readableSkills.get(item.key) !== item.name) return false;
    // A trace identifies skills by slug. A shared slug cannot identify one assignment.
    const slug = slugOf(item.name);
    return !!slug && !assignedSkills.some((other) => other !== item && slugOf(other.name) === slug);
  }).map(({ name }) => name);
  const live = useLiveRun(agent, {
    skills: liveSkillNames,
    servers: assignedTools.filter(({ paused }) => !paused).map(({ name }) => name),
    assignedSkillsOnly: true,
  });
  const skills = live ? liveItems(assignedSkills, live.rows.skills, live.rows.hidden, true) : assignedSkills;
  const tools = live ? liveItems(assignedTools, live.rows.servers, live.rows.hidden) : assignedTools;
  // The widest line: every finished run, or the most calls in the live one.
  const total = live ? Math.max(1, ...[...skills, ...tools].map(({ uses }) => uses ?? 0)) : finished;

  const note = live
    ? t(($) => $.agent_map.live_caption)
    : isPending
    ? null
    : isError || !use
      ? t(($) => $.agent_map.failed)
      : finished === 0
        ? t(($) => $.agent_map.no_runs)
        : t(($) => $.agent_map.caption, { total: finished });

  return (
    <ObjectSection title={t(($) => $.agent_map.title)}>
      {live && (
        <div className="flex flex-wrap items-start justify-between gap-x-4 gap-y-2 pb-2">
          <div className="min-w-0">
            {live.issue && <p className="text-body font-medium">{live.issue.title}</p>}
            <p className="text-body text-muted-foreground">
              {t(($) => $.run_timeline.so_far, { duration: formatDurationMs(live.durationMs) })}
              {live.rows.current && ` ${t(($) => $.run_timeline.using, { name: live.rows.current })}`}
            </p>
          </div>
          <div className="flex shrink-0 items-center gap-1 max-sm:-ml-2">
            <Button size="sm" variant="ghost" className={TOUCH} render={<AppLink href={paths.agentDetail(agent.id) + runTimelineSearch(live.run)} />} nativeButton={false}>
              {t(($) => $.run_timeline.link)}
            </Button>
            {live.issue && (
              <Button size="sm" variant="outline" className={TOUCH} render={<AppLink href={paths.issueDetail(issueRouteRef(live.issue))} />} nativeButton={false}>
                {t(($) => $.run_timeline.open_issue, { issue: live.issue.identifier })}
              </Button>
            )}
          </div>
        </div>
      )}
      <div className="@container">
        <div className="grid gap-y-2 @2xl:grid-cols-[minmax(0,1fr)_3rem_11rem_3rem_minmax(0,1fr)] @2xl:items-center">
          <div className={cn("mb-2 min-w-0 rounded-lg border bg-card px-3 py-2 @2xl:col-start-3 @2xl:row-start-2 @2xl:mb-0", live ? "border-brand" : "border-foreground")}>
            <p className="flex min-w-0 items-center gap-2 text-body font-medium">
              <span className={cn("size-2 shrink-0 rounded-full", availabilityConfig[availability].dotClass)} aria-hidden="true" />
              {/* The properties panel already says "Online" in words. */}
              {live ? t(($) => $.workload.working) : panelShown ? <span className="truncate">{agent.name}</span> : t(($) => $.availability[availability])}
            </p>
            {!panelShown && (
              <dl className="mt-1.5 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 text-caption">
                <Setting label={t(($) => $.inspector.prop_model)} value={agent.model || t(($) => $.pickers.model_default)} />
                {agent.thinking_level && <Setting label={t(($) => $.inspector.prop_thinking)} value={agent.thinking_level} />}
              </dl>
            )}
            {!panelShown && order && order.entries.length > 1 && (
              <p className="mt-1 text-caption text-muted-foreground">{t(($) => $.runtime_order.place.settings_short)}</p>
            )}
          </div>
          <Side
            side="left"
            title={t(($) => $.tabs.skills)}
            icon={SkillIcon}
            items={skills}
            total={total}
            live={!!live}
            empty={t(($) => $.tab_body.skills.empty_title)}
            add={t(($) => $.agent_map.add_skill)}
            onAdd={() => setAdding(true)}
            onManage={onManageSkills}
          />
          <Side
            side="right"
            title={t(($) => $.agent_map.tools)}
            icon={Plug}
            items={tools}
            total={total}
            live={!!live}
            empty={t(($) => $.agent_map.no_tools)}
            add={t(($) => $.agent_map.add_tool)}
            onAdd={providerSupportsMcpConfig(provider) ? onManageTools : undefined}
            onManage={onManageTools}
          />
        </div>
      </div>
      {note && (
        <div className="@container">
          {/* The live note explains the lines, which a narrow map leaves out. */}
          <p className={cn("text-caption text-muted-foreground", live && "@max-2xl:hidden")}>{note}</p>
        </div>
      )}
      <SkillAddDialog agent={agent} open={adding} onOpenChange={setAdding} />
    </ObjectSection>
  );
}

/** A small button keeps a full touch target on a phone. */
const TOUCH = "max-md:min-h-11 max-md:min-w-11";

function Setting({ label, value }: { label: string; value: string }) {
  return (
    <>
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="truncate text-right" title={value}>{value}</dd>
    </>
  );
}

function Side({
  side,
  title,
  icon: Icon,
  items,
  total,
  live,
  empty,
  add,
  onAdd,
  onManage,
}: {
  side: "left" | "right";
  title: string;
  icon: IconComponent;
  items: Item[];
  total: number;
  /** The counts are the calls of a run in progress. */
  live: boolean;
  empty: string;
  add: string;
  /** Left out when the agent's runtime cannot take more. */
  onAdd?: () => void;
  onManage: () => void;
}) {
  const { t } = useT("agents");
  // The most used first, so the rows that do not fit are the least used ones.
  // Live counts keep changing, so there a row moves up once, on its first call.
  const rank = ({ uses }: Item) => (live ? Math.min(uses ?? 0, 1) : (uses ?? 0));
  const sorted = [...items].sort((a, b) => rank(b) - rank(a));
  // A running call always has a row: it takes the place of the last idle one.
  const shown = new Set([...sorted.filter(({ now }) => now), ...sorted.filter(({ now }) => !now)].slice(0, MAX_ROWS));
  const rows = sorted.filter((item) => shown.has(item));
  const countText = ({ paused, uses, now }: Item) => {
    if (paused) return t(($) => $.agent_map.paused);
    if (uses === null) return null;
    if (!live) return uses === 0 ? t(($) => $.agent_map.not_seen) : t(($) => $.agent_map.used, { runs: uses, total });
    if (uses === 0) return t(($) => $.agent_map.not_yet);
    return now ? t(($) => $.agent_map.calls_now, { count: uses }) : t(($) => $.agent_map.calls, { count: uses });
  };
  const column = side === "left" ? "@2xl:col-start-1" : "@2xl:col-start-5";
  return (
    <>
      <h3 className={cn("text-label text-muted-foreground @2xl:row-start-1", column)}>{title}</h3>
      {rows.length === 0 ? (
        <p className={cn("text-body text-muted-foreground @2xl:row-start-2", column)}>{empty}</p>
      ) : (
        <ul aria-label={title} className={cn("min-w-0 @2xl:row-start-2", column)}>
          {rows.map((item) => (
            <li key={item.key} className={cn("flex h-8 items-center gap-2 text-body", (item.paused || item.uses === 0) && "text-muted-foreground")}>
              {item.restricted ? (
                <Lock className="size-4 shrink-0 text-muted-foreground" aria-label={t(($) => $.tab_body.skills.restricted_hint)} />
              ) : (
                <Icon className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
              )}
              <span className="min-w-0 flex-1 truncate" title={item.name}>{item.name}</span>
              <span className={cn("shrink-0 text-caption tabular-nums", item.now ? "font-medium text-brand" : "text-muted-foreground")}>
                {countText(item)}
              </span>
            </li>
          ))}
        </ul>
      )}
      <Lines side={side} rows={rows} total={total} />
      <div className={cn("-ml-2 flex flex-wrap items-center gap-1 @max-2xl:mb-2 @2xl:row-start-3 @2xl:self-start", column)}>
        {onAdd && (
          <Button size="sm" variant="ghost" className={TOUCH} onClick={onAdd}>
            <Plus />
            {add}
          </Button>
        )}
        {items.length > 0 && (
          <Button size="sm" variant="ghost" className={cn("text-muted-foreground", TOUCH)} aria-label={`${t(($) => $.sections.manage)}: ${title}`} onClick={onManage}>
            {items.length > rows.length ? `${t(($) => $.sections.view_all)} (${items.length})` : t(($) => $.sections.manage)}
          </Button>
        )}
      </div>
    </>
  );
}

/** One curve per row to the middle. The numbers in the rows say the same. */
function Lines({ side, rows, total }: { side: "left" | "right"; rows: Item[]; total: number }) {
  if (rows.length === 0) return null;
  const height = rows.length * ROW_HEIGHT;
  return (
    <svg
      aria-hidden="true"
      viewBox={`0 0 ${LINE_WIDTH} ${height}`}
      style={{ height }}
      className={cn("hidden w-full @2xl:row-start-2 @2xl:block", side === "left" ? "@2xl:col-start-2 @2xl:pl-1.5" : "@2xl:col-start-4 @2xl:-scale-x-100 @2xl:pl-1.5")}
      preserveAspectRatio="none"
      fill="none"
    >
      {rows.map(({ key, paused, uses, now }, index) => {
        const y = (index + 0.5) * ROW_HEIGHT;
        const used = !paused && !!uses;
        return (
          <path
            key={key}
            d={`M0 ${y} C${LINE_WIDTH / 2} ${y} ${LINE_WIDTH / 2} ${height / 2} ${LINE_WIDTH} ${height / 2}`}
            vectorEffect="non-scaling-stroke"
            strokeWidth={now ? 3 : used ? 1.5 + (4 * uses) / total : 1}
            strokeDasharray={now ? "8 6" : used ? undefined : "3 3"}
            className={now ? "stroke-brand" : used ? "stroke-brand/40" : "stroke-muted-foreground/40"}
          />
        );
      })}
    </svg>
  );
}
