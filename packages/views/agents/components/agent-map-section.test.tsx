// @vitest-environment jsdom

import { beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import type { Agent } from "@multica/core/types";
import enAgents from "../../locales/en/agents.json";
import enCommon from "../../locales/en/common.json";

const { getUse, listServers } = vi.hoisted(() => ({ getUse: vi.fn(), listServers: vi.fn() }));
vi.mock("@multica/core/api", () => ({ api: { getAgentToolUse: getUse, listAgentMcpServers: listServers } }));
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
  const { container } = render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <I18nProvider locale="en" resources={{ en: { common: enCommon, agents: enAgents } }}>
        <ObjectPanelShownContext.Provider value={panelShown}>
        <AgentMapSection
          agent={{ id: "a-1", model: "model-x", skills } as unknown as Agent}
          provider={provider}
          availability="online"
          onManageSkills={onManageSkills}
          onManageTools={onManageTools}
        />
        </ObjectPanelShownContext.Provider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  return container;
}
const rows = (list: string) => within(screen.getByRole("list", { name: list })).getAllByRole("listitem").map((row) => row.textContent);

describe("AgentMapSection", () => {
  beforeEach(() => {
    vi.clearAllMocks();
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
    const container = renderMap();
    await screen.findByText("18 of 20");
    expect(rows("Skills")).toEqual(["skill b18 of 20", `skill a${text.not_seen}`, `skill off${text.paused}`]);
    await screen.findByText("github");
    expect(rows(text.tools)).toEqual(["from-config9 of 20", "github5 of 20"]);
    const dashed = [...container.querySelectorAll("path[vector-effect]")].map((path) => path.hasAttribute("stroke-dasharray"));
    expect(dashed).toEqual([false, true, true, false, false]);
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
