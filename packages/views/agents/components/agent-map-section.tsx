"use client";

import { type ComponentProps, useContext, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { type AgentAvailability, providerSupportsMcpConfig } from "@multica/core/agents";
import { agentToolUseOptions } from "@multica/core/agents/tool-use";
import { useWorkspaceId } from "@multica/core/hooks";
import type { Agent } from "@multica/core/types";
import { agentMcpServersOptions } from "@multica/core/workspace/queries";
import { Button } from "@multica/ui/components/ui/button";
import { type IconComponent, Lock, Plug, Plus } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";
import { ObjectPanelShownContext, ObjectSection } from "../../layout/object-page";
import { SkillIcon } from "../../skills/lib/skill-icon";
import { availabilityConfig } from "../presence";
import { useListedOrder } from "./agent-runtime-place";
import { AgentSkillsSection } from "./agent-skills-section";
import { SkillAddDialog } from "./skill-add-dialog";

/** Rows per side. The rest is one click away, behind `onManage…`. */
const MAX_ROWS = 8;
/** Has to match the `h-8` of a row, so that each line meets its row. */
const ROW_HEIGHT = 32;
const LINE_WIDTH = 48;

/** `runs` is null while the use is unknown. */
type Item = { key: string; name: string; paused: boolean; restricted?: boolean; runs: number | null };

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
  const { data: use, isError, isPending } = useQuery(agentToolUseOptions(useWorkspaceId(), agent.id));
  const { data: assigned = [] } = useQuery(agentMcpServersOptions(agent.id));
  const [adding, setAdding] = useState(false);
  // The properties panel lists the model too, so only one of the two shows it.
  const panelShown = useContext(ObjectPanelShownContext);
  const order = useListedOrder(agent);

  // The assignments come from their own lists, so a failed count hides no row.
  const total = use?.runs ?? 0;
  const runsOf = (list: { id: string; runs: number }[] | undefined, id: string) =>
    total > 0 ? (list?.find((item) => item.id === id)?.runs ?? null) : null;
  const skills = agent.skills.map(({ id, name, enabled, restricted }): Item =>
    ({ key: id, name, restricted, paused: enabled === false, runs: runsOf(use?.skills, id) }));
  const tools = [
    ...assigned.map(({ id, name, enabled }): Item =>
      ({ key: id, name, paused: enabled === false, runs: runsOf(use?.servers, id) })),
    ...(use?.servers ?? [])
      .filter((server) => !server.id && !assigned.some(({ name }) => name === server.name))
      .map(({ name, runs }): Item => ({ key: `name:${name}`, name, paused: false, runs })),
  ];

  const note = isPending
    ? null
    : isError || !use
      ? t(($) => $.agent_map.failed)
      : total === 0
        ? t(($) => $.agent_map.no_runs)
        : t(($) => $.agent_map.caption, { total });

  return (
    <ObjectSection title={t(($) => $.agent_map.title)}>
      <div className="@container">
        <div className="grid gap-y-2 @2xl:grid-cols-[minmax(0,1fr)_3rem_11rem_3rem_minmax(0,1fr)] @2xl:items-center">
          <div className="mb-2 min-w-0 rounded-lg border border-foreground bg-card px-3 py-2 @2xl:col-start-3 @2xl:row-start-2 @2xl:mb-0">
            <p className="flex min-w-0 items-center gap-2 text-body font-medium">
              <span className={cn("size-2 shrink-0 rounded-full", availabilityConfig[availability].dotClass)} aria-hidden="true" />
              {/* The properties panel already says "Online" in words. */}
              {panelShown ? <span className="truncate">{agent.name}</span> : t(($) => $.availability[availability])}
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
            empty={t(($) => $.agent_map.no_tools)}
            add={t(($) => $.agent_map.add_tool)}
            onAdd={providerSupportsMcpConfig(provider) ? onManageTools : undefined}
            onManage={onManageTools}
          />
        </div>
      </div>
      {note && <p className="text-caption text-muted-foreground">{note}</p>}
      <SkillAddDialog agent={agent} open={adding} onOpenChange={setAdding} />
    </ObjectSection>
  );
}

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
  empty: string;
  add: string;
  /** Left out when the agent's runtime cannot take more. */
  onAdd?: () => void;
  onManage: () => void;
}) {
  const { t } = useT("agents");
  // The most used first, so the rows that do not fit are the least used ones.
  const rows = [...items].sort((a, b) => (b.runs ?? 0) - (a.runs ?? 0)).slice(0, MAX_ROWS);
  const column = side === "left" ? "@2xl:col-start-1" : "@2xl:col-start-5";
  return (
    <>
      <h3 className={cn("text-label text-muted-foreground @2xl:row-start-1", column)}>{title}</h3>
      {rows.length === 0 ? (
        <p className={cn("text-body text-muted-foreground @2xl:row-start-2", column)}>{empty}</p>
      ) : (
        <ul aria-label={title} className={cn("min-w-0 @2xl:row-start-2", column)}>
          {rows.map((item) => (
            <li key={item.key} className={cn("flex h-8 items-center gap-2 text-body", (item.paused || item.runs === 0) && "text-muted-foreground")}>
              {item.restricted ? (
                <Lock className="size-4 shrink-0 text-muted-foreground" aria-label={t(($) => $.tab_body.skills.restricted_hint)} />
              ) : (
                <Icon className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
              )}
              <span className="min-w-0 flex-1 truncate" title={item.name}>{item.name}</span>
              <span className="shrink-0 text-caption tabular-nums text-muted-foreground">
                {item.paused
                  ? t(($) => $.agent_map.paused)
                  : item.runs === 0
                    ? t(($) => $.agent_map.not_seen)
                    : item.runs !== null && t(($) => $.agent_map.used, { runs: item.runs, total })}
              </span>
            </li>
          ))}
        </ul>
      )}
      <Lines side={side} rows={rows} total={total} />
      <div className={cn("-ml-2 flex flex-wrap items-center gap-1 max-@2xl:mb-2 @2xl:row-start-3 @2xl:self-start", column)}>
        {onAdd && (
          <Button size="sm" variant="ghost" onClick={onAdd}>
            <Plus />
            {add}
          </Button>
        )}
        {items.length > 0 && (
          <Button size="sm" variant="ghost" className="text-muted-foreground" aria-label={`${t(($) => $.sections.manage)}: ${title}`} onClick={onManage}>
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
      {rows.map(({ key, paused, runs }, index) => {
        const y = (index + 0.5) * ROW_HEIGHT;
        const used = !paused && !!runs;
        return (
          <path
            key={key}
            d={`M0 ${y} C${LINE_WIDTH / 2} ${y} ${LINE_WIDTH / 2} ${height / 2} ${LINE_WIDTH} ${height / 2}`}
            vectorEffect="non-scaling-stroke"
            strokeWidth={used ? 1.5 + (4 * runs) / total : 1}
            strokeDasharray={used ? undefined : "3 3"}
            className={used ? "stroke-brand/40" : "stroke-muted-foreground/40"}
          />
        );
      })}
    </svg>
  );
}
