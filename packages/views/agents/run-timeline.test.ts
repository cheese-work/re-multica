// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { AgentTask, TimelineEntry } from "@multica/core/types";
import type { TimelineItem } from "../common/task-transcript";
import { handoffNotes, runChain, runSegments, timeAt, timelineRows } from "./run-timeline";

const at = (minute: number, second = 0) => new Date(Date.UTC(2026, 0, 5, 14, minute, second)).toISOString();

const run = (id: string, start: number | null, end: number | null, extra: Partial<AgentTask> = {}) =>
  ({
    id,
    agent_id: "agent-1",
    status: end === null ? "running" : "completed",
    created_at: at(start ?? 0),
    started_at: start === null ? null : at(start),
    completed_at: end === null ? null : at(end),
    ...extra,
  }) as AgentTask;

const rerunOf = (id: string) => ({ source: "direct_human", precise: true, rerun_of_task_id: id });

// Drained at 14:20, so the next run was queued before this one finished.
const drained = run("a", 16, 21);
const takeover = run("b", 21, null, { created_at: at(20), attribution: rerunOf("a") });

const use = (seq: number, tool: string, minute: number, input: Record<string, unknown> = {}, extra = {}): TimelineItem =>
  ({ seq, type: "tool_use", tool, callId: `c${seq}`, input, created_at: at(minute), ...extra });
const result = (seq: number, call: number, minute: number): TimelineItem =>
  ({ seq, type: "tool_result", callId: `c${call}`, created_at: at(minute) });

describe("runChain", () => {
  it("joins a drained run with the run that took over, from either end", () => {
    const runs = [takeover, drained, run("other", 1, 2)];
    expect(runChain(runs, "a").map(({ id }) => id)).toEqual(["a", "b"]);
    expect(runChain(runs, "b").map(({ id }) => id)).toEqual(["a", "b"]);
  });

  it("joins automatic retries but not a rerun by hand", () => {
    const retry = run("retry", 22, 23, { parent_task_id: "a" });
    const byHand = run("hand", 40, 41, { attribution: rerunOf("a") });
    expect(runChain([drained, retry, byHand], "a").map(({ id }) => id)).toEqual(["a", "retry"]);
    expect(runChain([drained, retry, byHand], "hand").map(({ id }) => id)).toEqual(["hand"]);
  });

  it("leaves out a run that has not started, survives a cycle and knows no other run", () => {
    expect(runChain([drained, { ...takeover, started_at: null }], "a").map(({ id }) => id)).toEqual(["a"]);
    const x = run("x", 1, 2, { parent_task_id: "y" });
    const y = run("y", 3, 4, { parent_task_id: "x" });
    expect(runChain([x, y], "x").map(({ id }) => id)).toContain("x");
    expect(runChain([drained], "missing")).toEqual([]);
  });
});

describe("runSegments", () => {
  it("leaves the wait between runs out of the axis", () => {
    const segments = runSegments([run("a", 0, 5), run("b", 45, 50)], 0);
    expect(segments.map(({ left, width }) => [left, width])).toEqual([[0, 0.5], [0.5, 0.5]]);
    expect(new Date(timeAt(segments, 0.75)).toISOString()).toBe(at(47, 30));
  });

  it("keeps a very short run wide enough to read", () => {
    const [short, long] = runSegments([run("a", 0, 0), run("b", 1, 59)], 0);
    expect(short!.width).toBeGreaterThan(0.15);
    expect(short!.width + long!.width).toBeCloseTo(1);
  });
});

describe("timelineRows", () => {
  const segments = runSegments([drained, takeover], Date.parse(at(26)));
  const rows = (items: TimelineItem[], runId = "b") =>
    timelineRows(segments, new Map([[runId, items]]), { skills: ["Git History", "proofread"], servers: ["GitHub"] });

  it("counts a skill however the tool opens it, but not a write to its file", () => {
    const { skills } = rows([
      use(1, "Skill", 22, { skill: "git-history" }),
      use(2, "Bash", 23, { command: "cat .agents/skills/git-history-multica/SKILL.md" }),
      use(3, "Write", 24, { file_path: "skills/proofread/SKILL.md" }),
    ]);
    expect(skills.map(({ name, bars }) => [name, bars.length])).toEqual([["Git History", 2], ["proofread", 0]]);
  });

  it("finds the server in both ways of naming one, and lists one that is not assigned", () => {
    const { servers } = rows([
      use(1, "mcp__github__list_pulls", 22),
      use(2, "list_pulls", 23, { server: "github", arguments: {} }),
      use(3, "mcp__tracker__get", 24),
    ]);
    expect(servers.map(({ name, bars }) => [name, bars.length])).toEqual([["GitHub", 2], ["tracker", 1]]);
  });

  it("draws a call as long as it took and one in flight up to now", () => {
    const { servers, current } = rows([
      use(1, "mcp__github__a", 21),
      result(2, 1, 22),
      use(3, "mcp__github__b", 25),
    ]);
    const [done, open] = servers[0]!.bars;
    expect([done!.start, done!.width]).toEqual([0.5, expect.closeTo(0.1)]);
    expect(open!.start + open!.width).toBeCloseTo(1);
    expect(current).toBe("GitHub");
    expect(servers[0]!.now).toBe(true);
  });

  it("does not call an unanswered call of an ended run current", () => {
    const { servers, current } = rows([use(1, "mcp__github__a", 17)], "a");
    expect(servers[0]!.bars[0]!.width).toBe(0);
    expect(servers[0]!.now).toBeUndefined();
    expect(current).toBeNull();
  });

  it("tells when the server withheld the details", () => {
    expect(rows([use(1, "Bash", 22, {}, { detailsHidden: true })]).hidden).toBe(true);
    expect(rows([use(1, "Bash", 22)]).hidden).toBe(false);
  });
});

describe("handoffNotes", () => {
  const comment = (id: string, task: string, minute: number, content: string) =>
    ({ id, type: "comment", source_task_id: task, created_at: at(minute), content }) as TimelineEntry;

  it("takes the last comment of the drained run", () => {
    const notes = handoffNotes([drained, takeover], [
      comment("2", "a", 20, "Read 14 of 31."),
      comment("1", "a", 17, "Starting."),
      comment("3", "b", 23, "Continuing."),
    ]);
    expect(notes).toEqual([{ run: drained, at: at(20), content: "Read 14 of 31." }]);
  });

  it("says so when the drained run left no comment, and is silent after a retry", () => {
    expect(handoffNotes([drained, takeover], [])[0]!.content).toBeNull();
    expect(handoffNotes([drained, run("c", 22, 23, { parent_task_id: "a" })], [comment("1", "a", 20, "x")])).toEqual([]);
  });
});
