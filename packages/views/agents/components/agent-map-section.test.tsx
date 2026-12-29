// @vitest-environment jsdom

import { beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import type { Agent, AgentTask } from "@multica/core/types";
import enAgents from "../../locales/en/agents.json";
import enCommon from "../../locales/en/common.json";

const { getUse, listServers, getSnapshot, listRuns, listMessages } = vi.hoisted(() => ({
  getUse: vi.fn(), listServers: vi.fn(), getSnapshot: vi.fn(), listRuns: vi.fn(), listMessages: vi.fn(),
}));
vi.mock("@multica/core/api", async (original) => ({
  ...(await original<object>()),
  api: {
    getAgentToolUse: getUse,
    listAgentMcpServers: listServers,
    getAgentTaskSnapshot: getSnapshot,
    listTasksByIssue: listRuns,
    listTaskMessages: listMessages,
    getIssue: async () => ({ id: "issue-1", identifier: "DEMO-7", title: "Write the notes" }),
  },
}));
vi.mock("@multica/core/realtime", async (original) => ({ ...(await original<object>()), useTaskMessageSubscription: vi.fn() }));
vi.mock("@multica/core/paths", async (original) => ({
  ...(await original<object>()),
  useWorkspacePaths: () => ({ agentDetail: (id: string) => `/ws/agents/${id}`, issueDetail: (ref: string) => `/ws/issues/${ref}` }),
}));
vi.mock("../../navigation", async (original) => ({
  ...(await original<object>()),
  AppLink: ({ href, className, children }: { href: string; className?: string; children?: React.ReactNode }) => <a href={href} className={className}>{children}</a>,
}));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));
vi.mock("./skill-add-dialog", () => ({ SkillAddDialog: ({ open }: { open: boolean }) => (open ? <p>add dialog</p> : null) }));

vi.mock("./agent-skills-section", () => ({ AgentSkillsSection: () => <p>skills section</p> }));

import { ObjectPanelShownContext } from "../../layout/object-page";
import { AgentMapSection, SkillsSectionWithoutMap } from "./agent-map-section";

const text = enAgents.agent_map;
const skill = (id: string, over = {}) => ({ id, name: `skill ${id}`, description: "", ...over });
const onManageSkills = vi.fn();
const onManageTools = vi.fn();

function renderMap(skills = [skill("a"), skill("b"), skill("off", { enabled: false })], provider = "claude", panelShown = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const map = (currentSkills: typeof skills) => (
    <AgentMapSection
      agent={{ id: "a-1", model: "model-x", skills: currentSkills } as unknown as Agent}
      provider={provider}
      availability="online"
      onManageSkills={onManageSkills}
      onManageTools={onManageTools}
    />
  );
  const view = render(map(skills), { wrapper: ({ children }) => (
    <QueryClientProvider client={client}>
      <I18nProvider locale="en" resources={{ en: { common: enCommon, agents: enAgents } }}>
        <ObjectPanelShownContext.Provider value={panelShown}>
          {children}
        </ObjectPanelShownContext.Provider>
      </I18nProvider>
    </QueryClientProvider>
  ) });
  return { container: view.container, setSkills: (nextSkills: typeof skills) => view.rerender(map(nextSkills)) };
}
const rows = (list: string) => within(screen.getByRole("list", { name: list })).getAllByRole("listitem").map((row) => row.textContent);

describe("AgentMapSection", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    getSnapshot.mockResolvedValue([]);
    listServers.mockResolvedValue([{ id: "s-1", name: "github", enabled: true }]);
    getUse.mockResolvedValue({
      runs: 20,
      skills: [{ id: "b", name: "skill b", runs: 18 }, { id: "a", name: "skill a", runs: 0 }],
      servers: [{ id: "s-1", name: "github", runs: 5 }, { id: "", name: "from-config", runs: 9 }],
    });
  });

  it("leaves the model to the properties panel while that is on screen", () => {
    renderMap(undefined, "claude", true);
    expect(screen.queryByText("model-x")).toBeNull();
    cleanup();
    renderMap();
    expect(screen.getByText("model-x")).toBeInTheDocument();
  });

  it("puts the most used first, and tells no use apart from paused", async () => {
    const { container } = renderMap();
    await screen.findByText("18 of 20");
    expect(rows("Skills")).toEqual(["skill b18 of 20", `skill a${text.not_seen}`, `skill off${text.paused}`]);
    await screen.findByText("github");
    expect(rows(text.tools)).toEqual(["from-config9 of 20", "github5 of 20"]);
    const dashed = [...container.querySelectorAll("path[vector-effect]")].map((path) => path.hasAttribute("stroke-dasharray"));
    expect(dashed).toEqual([false, true, true, false, false]);
  });

  describe("while a run is live", () => {
    const FIRST = "11111111-1111-4111-8111-111111111111";
    const SECOND = "22222222-2222-4222-8222-222222222222";
    const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
    const run = (id: string, over: Partial<AgentTask>) =>
      ({ id, agent_id: "a-1", issue_id: "issue-1", status: "running", created_at: ago(6), started_at: ago(5), completed_at: null, ...over }) as AgentTask;
    const drained = run(FIRST, { status: "completed", created_at: ago(10), started_at: ago(10), completed_at: ago(5) });
    const working = run(SECOND, { attribution: { source: "direct_human", precise: true, rerun_of_task_id: FIRST } });
    const call = (task_id: string, seq: number, tool: string, over = {}) =>
      ({ task_id, issue_id: "issue-1", seq, type: "tool_use", tool, call_id: `c${seq}`, created_at: ago(4), ...over });
    const answer = (task_id: string, seq: number, tool: string) => call(task_id, seq + 1, tool, { type: "tool_result", call_id: `c${seq}`, created_at: ago(3) });

    beforeEach(() => {
      getSnapshot.mockResolvedValue([working, run("other", { agent_id: "a-2", started_at: ago(1) })]);
      listRuns.mockResolvedValue([working, drained]);
      listMessages.mockImplementation(async (id: string) => id === FIRST
        ? [call(FIRST, 1, "Skill", { input: { skill: "skill-a" } }), answer(FIRST, 1, "Skill"), call(FIRST, 3, "mcp__github__list"), answer(FIRST, 3, "mcp__github__list")]
        : [call(SECOND, 1, "mcp__tracker__get"), answer(SECOND, 1, "mcp__tracker__get"), call(SECOND, 3, "mcp__github__get")]);
    });

    it("counts the calls of the whole piece of work and marks the one in flight", async () => {
      const { container } = renderMap();
      await screen.findByText("2 calls, now");
      expect(rows("Skills")).toEqual(["skill a1 call", `skill b${text.not_yet}`, `skill off${text.paused}`]);
      expect(rows(text.tools)).toEqual(["github2 calls, now", "tracker1 call", `from-config${text.not_yet}`]);
      expect(container.querySelectorAll('path[stroke-dasharray="8 6"]')).toHaveLength(1);
      expect(screen.getByText(enAgents.workload.working)).toBeInTheDocument();
      expect(screen.getByText(text.live_caption)).toBeInTheDocument();
      expect(screen.getByText(/Using github\./)).toBeInTheDocument();
      expect(await screen.findByText("Write the notes")).toBeInTheDocument();
      expect(screen.getByText("Open DEMO-7")).toHaveAttribute("href", "/ws/issues/DEMO-7");
      expect(screen.getByText(enAgents.run_timeline.link)).toHaveAttribute("href", `/ws/agents/a-1?run=${SECOND}&issue=issue-1`);
    });

    it("counts only readable assigned skills in the live map and its caption", async () => {
      getUse.mockResolvedValue({ runs: 0, skills: [{ id: "a", name: "skill a", runs: 0 }], servers: [] });
      listMessages.mockImplementation(async (id: string) => id === FIRST ? [] : [
        call(SECOND, 1, "Skill", { input: { skill: "skill-a-multica" } }), answer(SECOND, 1, "Skill"),
        call(SECOND, 3, "Skill", { input: { skill: "skill-b" } }), answer(SECOND, 3, "Skill"),
        call(SECOND, 5, "mcp__github__get"), answer(SECOND, 5, "mcp__github__get"),
        call(SECOND, 7, "Skill", { input: { skill: "unlisted-skill" } }),
      ]);
      const { container } = renderMap([skill("a"), skill("b", { restricted: true })]);
      await screen.findByText(text.live_caption);
      expect(rows("Skills")).toEqual(["skill a1 call", "skill b"]);
      expect(rows(text.tools)).toEqual(["github1 call"]);
      expect(screen.getByLabelText(enAgents.tab_body.skills.restricted_hint)).toBeInTheDocument();
      expect(screen.queryByText(/Using /)).toBeNull();
      expect(screen.queryByText("unlisted-skill")).toBeNull();
      expect(container.querySelectorAll('path[stroke-dasharray="8 6"]')).toHaveLength(0);
    });

    it.each([
      ["assignment", []],
      ["rename", [skill("a", { name: "Old name" })]],
    ])("refreshes live usage on %s without remounting the map", async (_name, previous) => {
      getUse.mockResolvedValueOnce({
        runs: 0, skills: previous.map(({ id, name }) => ({ id, name, runs: 0 })), servers: [],
      }).mockResolvedValue({ runs: 0, skills: [{ id: "a", name: "skill a", runs: 0 }], servers: [] });
      const { setSkills } = renderMap(previous);
      await screen.findByText("2 calls, now");
      setSkills([skill("a")]);
      await vi.waitFor(() => expect(rows("Skills")).toEqual(["skill a1 call"]));
      expect(getUse).toHaveBeenCalledTimes(2);
    });

    it("keeps live tool usage when the skill projection fails", async () => {
      getUse.mockRejectedValue(new Error("no"));
      renderMap();
      await screen.findByText("2 calls, now");
      expect(rows("Skills")).toEqual(["skill a", "skill b", `skill off${text.paused}`]);
      expect(screen.getByText(/Using github\./)).toBeInTheDocument();
    });

    it("avoids crediting a restricted assignment's ambiguous name to a readable skill", async () => {
      renderMap([skill("a"), skill("b", { name: "skill a-multica", restricted: true })]);
      await screen.findByText("2 calls, now");
      expect(rows("Skills")).toEqual(["skill a", "skill a-multica"]);
    });

    it("keeps a row for the running tool when eight others come first", async () => {
      const names = Array.from({ length: 9 }, (_, index) => `tool-${index + 1}`);
      listServers.mockResolvedValue(names.map((name) => ({ id: name, name, enabled: true })));
      listMessages.mockImplementation(async (id: string) => id === FIRST ? [] : [
        ...names.slice(0, 8).flatMap((name, index) => [call(SECOND, index * 2 + 1, `mcp__${name}__get`), answer(SECOND, index * 2 + 1, `mcp__${name}__get`)]),
        call(SECOND, 17, "mcp__tool-9__get"),
      ]);
      const { container } = renderMap();
      await screen.findByText("1 call, now");
      expect(rows(text.tools)).toEqual([...names.slice(0, 7).map((name) => `${name}1 call`), "tool-91 call, now"]);
      expect(container.querySelectorAll('path[stroke-dasharray="8 6"]')).toHaveLength(1);
    });

    it("gives every action a full target on a phone", async () => {
      renderMap();
      await screen.findByText("Write the notes");
      const targets = [
        ...[enAgents.run_timeline.link, "Open DEMO-7"].map((name) => screen.getByText(name).closest("a")),
        ...[text.add_skill, text.add_tool, /: Skills$/, new RegExp(`: ${text.tools}$`)].map((name) => screen.getByRole("button", { name })),
      ];
      for (const target of targets) expect(target).toHaveClass("max-md:min-h-11", "max-md:min-w-11");
    });

    it("claims no missing use when the server withheld the details", async () => {
      listMessages.mockResolvedValue([call(SECOND, 1, "Bash", { details_hidden: true })]);
      renderMap();
      await screen.findByText(text.live_caption);
      expect(rows("Skills")).toEqual(["skill a", "skill b", `skill off${text.paused}`]);
    });

    it("shows no partial count when an earlier log was cleared", async () => {
      listRuns.mockResolvedValue([working, { ...drained, transcript_purged_at: ago(1) }]);
      renderMap();
      // Wait past the load: an intact chain shows the live caption within this time.
      await expect(screen.findByText(text.live_caption)).rejects.toThrow();
      expect(listMessages).toHaveBeenCalledWith(SECOND);
      expect(screen.getByText("18 of 20")).toBeInTheDocument();
      expect(screen.queryByText(text.not_yet)).toBeNull();
    });

    it.each([
      ["the log cannot be read", () => listMessages.mockRejectedValue(new Error("no"))],
      ["the run is a chat", () => getSnapshot.mockResolvedValue([run(SECOND, { issue_id: "", chat_session_id: "chat-1" })])],
    ])("keeps the counts of the finished runs when %s", async (_name, arrange) => {
      arrange();
      renderMap();
      expect(await screen.findByText("18 of 20")).toBeInTheDocument();
      await vi.waitFor(() => expect(getSnapshot).toHaveBeenCalled());
      expect(screen.queryByText(text.live_caption)).toBeNull();
      expect(screen.getByText(enAgents.availability.online)).toBeInTheDocument();
    });
  });

  it.each([
    ["the counts fail", () => getUse.mockRejectedValue(new Error("no")), text.failed],
    ["the counts are unreadable", () => getUse.mockResolvedValue(null), text.failed],
    ["no run has finished", () => getUse.mockResolvedValue({ runs: 0, skills: [{ id: "a", name: "skill a", runs: 0 }], servers: [] }), text.no_runs],
  ])("keeps the assignments and claims no use when %s", async (_name, arrange, note) => {
    arrange();
    renderMap();
    expect(await screen.findByText(note)).toBeInTheDocument();
    expect(await screen.findByText("github")).toBeInTheDocument();
    expect(rows("Skills")).toEqual(["skill a", "skill b", `skill off${text.paused}`]);
    expect(screen.queryByText(text.not_seen)).toBeNull();
  });

  it("opens the existing places to add and manage", async () => {
    renderMap(Array.from({ length: 10 }, (_, index) => skill(`n${index}`)));
    await screen.findByText("github");
    expect(rows("Skills")).toHaveLength(8);
    fireEvent.click(screen.getByRole("button", { name: /: Skills$/ }));
    expect(onManageSkills).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: text.add_tool }));
    expect(onManageTools).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: text.add_skill }));
    expect(screen.getByText("add dialog")).toBeInTheDocument();
  });

  it.each([
    ["an editor", true, null, 0],
    ["a viewer", false, null, 1],
    ["an archived agent", true, "2026-01-01T00:00:00Z", 1],
  ])("lists the skills in one place for %s", (_name, canEdit, archived_at, sections) => {
    render(<SkillsSectionWithoutMap agent={{ archived_at } as Agent} canEdit={canEdit} onManage={vi.fn()} />);
    expect(screen.queryAllByText("skills section")).toHaveLength(sections);
  });

  it("offers no tool to an agent whose runtime cannot take one", () => {
    renderMap([], "unknown-runtime");
    expect(screen.getByText(enAgents.tab_body.skills.empty_title)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: text.add_tool })).toBeNull();
  });
});
