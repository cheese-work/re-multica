import type { AgentSkillRef, AgentTask, TimelineEntry } from "@multica/core/types";
import { buildSteps, type TraceCallStep } from "../common/task-transcript/build-steps";
import type { TimelineItem } from "../common/task-transcript";

/** A segment never gets narrower than this share, so its label stays legible. */
const MIN_SHARE = 0.2;

const ms = (iso: string | null | undefined): number => Date.parse(iso ?? "");

/** Added to the path of the run's agent, opens the timeline. */
export const runTimelineSearch = (run: AgentTask) => `?run=${run.id}&issue=${run.issue_id}`;

/** The next run was queued while this one still worked: the machine was drained. */
export function wasHandedOver(run: AgentTask, next: AgentTask | undefined): boolean {
  return (
    next?.attribution?.rerun_of_task_id === run.id &&
    (!run.completed_at || ms(next.created_at) < ms(run.completed_at))
  );
}

/**
 * The runs that did one piece of work: the given run, what it took over from
 * and what took over from it, oldest first. A rerun by hand starts the work
 * again, so it is a timeline of its own.
 */
export function runChain(runs: AgentTask[], runId: string): AgentTask[] {
  const byId = new Map(runs.map((run) => [run.id, run]));
  const previous = (run: AgentTask) => {
    const retried = byId.get(run.attribution?.retry_of_task_id || run.parent_task_id || "");
    if (retried) return retried;
    const rerun = byId.get(run.attribution?.rerun_of_task_id ?? "");
    return rerun && wasHandedOver(rerun, run) ? rerun : undefined;
  };
  const rootOf = (run: AgentTask) => {
    const seen = new Set<string>();
    let root = run;
    for (let up = previous(run); up && up.agent_id === run.agent_id && !seen.has(up.id); up = previous(up)) {
      seen.add(up.id);
      root = up;
    }
    return root.id;
  };
  const run = byId.get(runId);
  if (!run) return [];
  const root = rootOf(run);
  return runs
    .filter((other) => other.agent_id === run.agent_id && !!other.started_at && rootOf(other) === root)
    .sort((a, b) => ms(a.started_at) - ms(b.started_at));
}

export interface RunSegment {
  run: AgentTask;
  startMs: number;
  endMs: number;
  /** Position on the axis, 0 to 1. */
  left: number;
  width: number;
}

/**
 * Lays the runs side by side by how long each worked. The wait between two runs
 * is left out: it can be hours, and nothing happens in it.
 */
export function runSegments(chain: AgentTask[], nowMs: number): RunSegment[] {
  const spans = chain.map((run) => {
    const startMs = ms(run.started_at);
    const endMs = run.completed_at ? ms(run.completed_at) : nowMs;
    return { run, startMs, endMs: Math.max(endMs, startMs + 1) };
  });
  const total = spans.reduce((sum, { startMs, endMs }) => sum + endMs - startMs, 0);
  const weights = spans.map(({ startMs, endMs }) => Math.max((endMs - startMs) / total, MIN_SHARE));
  const weightTotal = weights.reduce((sum, weight) => sum + weight, 0);
  let left = 0;
  return spans.map((span, index) => {
    const segment = { ...span, left, width: weights[index]! / weightTotal };
    left += segment.width;
    return segment;
  });
}

/** The wall-clock time at a position on the axis. */
export function timeAt(segments: RunSegment[], position: number): number {
  const segment = segments.findLast(({ left }) => left <= position) ?? segments[0]!;
  const within = Math.min(1, (position - segment.left) / segment.width);
  return segment.startMs + within * (segment.endMs - segment.startMs);
}

export interface TimelineBar {
  start: number;
  width: number;
}

export interface TimelineRow {
  key: string;
  name: string;
  bars: TimelineBar[];
  /** The call still in flight uses this one. */
  now?: boolean;
}

/** The daemon adds "-multica" to a skill when the machine has one of that name. */
export const slugOf = (name: string) =>
  name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").replace(/-multica(-\d+)?$/, "");

/** The trace names skills by slug, so a shared slug cannot identify one assignment. */
export function readableAssignedSkills(skills: readonly AgentSkillRef[], projection?: ReadonlyMap<string, string>): AgentSkillRef[] {
  return skills.filter((skill) => {
    if (skill.restricted || (projection && projection.get(skill.id) !== skill.name)) return false;
    const slug = slugOf(skill.name);
    return !!slug && !skills.some((other) => other !== skill && slugOf(other.name) === slug);
  });
}

const text = (value: unknown) => (typeof value === "string" ? value : "");
const WRITES = new Set(["write", "edit", "multiedit"]);

/** What one call used, by the rules `GET /api/agents/{id}/tool-use` counts with. */
export function callUses({ tool, call }: TraceCallStep): { skills: string[]; server: string } {
  const input = call?.input ?? {};
  const name = tool.toLowerCase();
  let server = "";
  if (tool.startsWith("mcp__")) server = tool.split("__")[1] ?? "";
  // Codex reports an MCP call as {server, arguments}.
  else if (Object.keys(input).every((key) => key === "server" || key === "arguments")) server = text(input.server);

  const skills = new Set<string>();
  if (name === "skill") {
    skills.add(text(input.skill) || text(input.name) || text(input.command) || text(input.id));
  } else if (!WRITES.has(name)) {
    // Other tools load a skill by reading its file.
    const reads = text(input.command) || text(input.cmd) || text(input.file_path) || text(input.filePath) || text(input.path);
    for (const match of reads.matchAll(/([^/\\"'\s]+)\/SKILL\.md/g)) skills.add(match[1]!);
  }
  return { skills: [...skills].filter(Boolean), server };
}

export interface TimelineRows {
  skills: TimelineRow[];
  servers: TimelineRow[];
  /** What the call still in flight uses. */
  current: string | null;
  /** The server withheld what some calls did, so a missing skill may be a used one. */
  hidden: boolean;
}

export interface TimelineAssignments {
  skills: string[];
  servers: string[];
  /** When supplied, the run timeline also shows usage outside the current assignments. */
  assignedSkillKeys?: ReadonlySet<string>;
  /** Disabled assignments appear only when the run recorded usage. */
  usedOnlySkillKeys?: ReadonlySet<string>;
}

/** Rows for readable assignments and eligible usage recorded in the runs. */
export function timelineRows(
  segments: RunSegment[],
  itemsByRun: ReadonlyMap<string, TimelineItem[]>,
  assigned: TimelineAssignments,
): TimelineRows {
  const rowsOf = (names: string[]) =>
    new Map(names.map((name): [string, TimelineRow] => [slugOf(name), { key: slugOf(name), name, bars: [] }]));
  const skills = rowsOf(assigned.skills);
  const servers = rowsOf(assigned.servers);
  const add = (rows: Map<string, TimelineRow>, name: string, bar: TimelineBar | null) => {
    const key = slugOf(name);
    if (!key) return null;
    const row = rows.get(key) ?? { key, name, bars: [] };
    rows.set(key, row);
    if (bar) row.bars.push(bar);
    return row;
  };

  let current: TimelineRow[] = [];
  let hidden = false;
  for (const segment of segments) {
    const length = segment.endMs - segment.startMs;
    const at = (time: number) =>
      segment.left + segment.width * Math.min(1, Math.max(0, (time - segment.startMs) / length));
    for (const step of buildSteps(itemsByRun.get(segment.run.id) ?? [])) {
      if (step.kind !== "call") continue;
      hidden ||= step.call?.detailsHidden === true;
      const inFlight = segment.run.status === "running" && !step.result;
      const startedMs = ms(step.startedAt);
      const start = at(Number.isFinite(startedMs) ? startedMs : segment.startMs);
      const end = inFlight ? segment.left + segment.width : at(startedMs + (step.durationMs ?? 0)) || start;
      const { skills: usedSkills, server } = callUses(step);
      const used = [
        ...usedSkills
          .filter((name) => {
            const key = slugOf(name);
            return skills.has(key) || (assigned.assignedSkillKeys && !assigned.assignedSkillKeys.has(key));
          })
          .map((name) => add(skills, name, { start, width: end - start })),
        add(servers, server, { start, width: end - start }),
      ].filter((row) => row !== null);
      if (inFlight) current = used;
    }
  }
  for (const row of current) row.now = true;
  const skillRows = [...skills.values()].filter(({ key, bars }) => bars.length > 0 || !assigned.usedOnlySkillKeys?.has(key));
  return { skills: skillRows, servers: [...servers.values()], current: current[0]?.name ?? null, hidden };
}

export interface HandoffNote {
  run: AgentTask;
  /** When the next run took over. */
  at: string;
  /** Null when the run left without posting one. */
  content: string | null;
}

/** The last comment each drained run left for the run that took over. */
export function handoffNotes(chain: AgentTask[], timeline: TimelineEntry[]): HandoffNote[] {
  return chain.flatMap((run, index) => {
    const next = chain[index + 1];
    if (!next || !wasHandedOver(run, next)) return [];
    const note = timeline
      .filter((entry) => entry.type === "comment" && entry.source_task_id === run.id && !entry.deleted_at && !!entry.content)
      .sort((a, b) => ms(a.created_at) - ms(b.created_at))
      .at(-1);
    return [{ run, at: note?.created_at ?? next.started_at ?? next.created_at, content: note?.content ?? null }];
  });
}
