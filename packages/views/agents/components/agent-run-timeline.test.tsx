// @vitest-environment jsdom

import { beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { ApiError } from "@multica/core/api";
import type { Agent, AgentRuntime, AgentTask, TimelineEntry } from "@multica/core/types";
import type { TaskMessagePayload } from "@multica/core/types/events";
import { I18nProvider } from "@multica/core/i18n/react";
import enAgents from "../../locales/en/agents.json";
import { NavigationProvider, type NavigationAdapter } from "../../navigation";
import { getTestResources } from "../../test/i18n";

const api = vi.hoisted(() => ({
  getIssue: vi.fn(),
  listTasksByIssue: vi.fn(),
  listTaskMessages: vi.fn(),
  listTimeline: vi.fn(),
  listAgentMcpServers: vi.fn(),
  getTaskUsage: vi.fn(),
  getAgentRuntimeOrder: vi.fn(),
}));
const mobile = vi.hoisted(() => ({ current: false }));
vi.mock("@multica/core/api", async (original) => ({ ...(await original<object>()), api }));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));
vi.mock("@multica/core/realtime", async (original) => ({ ...(await original<object>()), useTaskMessageSubscription: vi.fn() }));
vi.mock("@multica/core/paths", async (original) => ({
  ...(await original<object>()),
  useWorkspacePaths: () => ({ agents: () => "/ws/agents", agentDetail: (id: string) => `/ws/agents/${id}`, issueDetail: (ref: string) => `/ws/issues/${ref}` }),
}));
vi.mock("@multica/core/workspace/hooks", () => ({ useActorName: () => ({ getActorName: () => "Sam" }) }));
vi.mock("@multica/ui/hooks/use-mobile", () => ({ useIsMobile: () => mobile.current, useIsCoarsePointer: () => false }));
vi.mock("../../common/use-viewing-timezone", () => ({ useViewingTimezone: () => "UTC" }));
vi.mock("../../editor/readonly-content", () => ({ ReadonlyContent: ({ content }: { content: string }) => <p>{content}</p> }));
vi.mock("../../layout/object-page", async (original) => ({
  ...(await original<object>()),
  ObjectPage: ({ leaf, actions, panel, children }: Record<string, React.ReactNode>) => (
    <div>{leaf}{actions}<aside>{panel}</aside><main>{children}</main></div>
  ),
}));

import { AgentRunTimeline } from "./agent-run-timeline";

const text = enAgents.run_timeline;
const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
const agent = {
  id: "agent-1", name: "Release writer", model: "model-x", thinking_level: "medium", runtime_id: "rt-maple",
  skills: [{ id: "s1", name: "changelog" }, { id: "s2", name: "proofread" }],
} as Agent;
const runtime = (id: string, name: string) =>
  ({ id, name: `Claude (${name})`, provider: "claude", daemon_id: id, device_info: name, runtime_mode: "local", status: "online", owner_id: "u-1" }) as AgentRuntime;
const run = (id: string, over: Partial<AgentTask>) =>
  ({ id, agent_id: "agent-1", issue_id: "issue-1", status: "completed", created_at: ago(10), started_at: ago(10), completed_at: ago(5), ...over }) as AgentTask;
const FIRST = "11111111-1111-4111-8111-111111111111";
const SECOND = "22222222-2222-4222-8222-222222222222";
const drained = run(FIRST, { runtime_id: "rt-cedar" });
const takeover = run(SECOND, {
  runtime_id: "rt-maple", status: "running", created_at: ago(6), started_at: ago(5), completed_at: null,
  attribution: { source: "direct_human", precise: true, rerun_of_task_id: FIRST },
});
const call = (taskId: string, seq: number, tool: string, minutes: number, over: Partial<TaskMessagePayload> = {}) =>
  ({ task_id: taskId, issue_id: "issue-1", seq, type: "tool_use", tool, created_at: ago(minutes), ...over }) as TaskMessagePayload;

function renderTimeline(runId = SECOND, issueRef = "issue-1", viewingAgent = agent, canEdit = true) {
  const navigation = { push: vi.fn(), replace: vi.fn(), back: vi.fn(), pathname: "/", searchParams: new URLSearchParams(), getShareableUrl: (path: string) => path } as unknown as NavigationAdapter;
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <I18nProvider locale="en" resources={getTestResources()}>
        <NavigationProvider value={navigation}>
          <AgentRunTimeline
            agent={viewingAgent} runtimes={[runtime("rt-cedar", "cedar-02"), runtime("rt-maple", "maple-01")]}
            currentUserId="u-1" canEdit={canEdit} runId={runId} issueRef={issueRef}
          />
        </NavigationProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
}
const row = (name: string) => within(screen.getByText(name).closest("li")!);

describe("AgentRunTimeline", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mobile.current = false;
    api.getIssue.mockResolvedValue({ id: "issue-1", identifier: "ORC-118", title: "Writing the release notes" });
    api.listTasksByIssue.mockResolvedValue([takeover, drained]);
    api.listTimeline.mockResolvedValue([
      { id: "c1", type: "comment", source_task_id: FIRST, created_at: ago(5), content: "Read 14 of 31." } as TimelineEntry,
    ]);
    api.listAgentMcpServers.mockResolvedValue([{ id: "m1", name: "GitHub", enabled: true }, { id: "m2", name: "Slack", enabled: true }]);
    api.getTaskUsage.mockResolvedValue([{ model: "model-used" }]);
    api.getAgentRuntimeOrder.mockResolvedValue({ entries: [{ runtime_id: "rt-maple", blocked: "" }, { runtime_id: "rt-cedar", blocked: "" }] });
    api.listTaskMessages.mockImplementation((id: string) => Promise.resolve(
      id === FIRST
        ? [call(FIRST, 1, "Skill", 9, { input: { skill: "changelog" } })]
        : [call(SECOND, 1, "mcp__github__list_pulls", 1)],
    ));
  });

  it("shows both machines, every call and the handoff note of one piece of work", async () => {
    renderTimeline();
    expect(await screen.findByText("cedar-02, then drained")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Writing the release notes" })).toBeInTheDocument();
    expect(screen.getByText(/Using GitHub\./)).toBeInTheDocument();
    expect(row("changelog").getByText("1")).toBeInTheDocument();
    expect(row("proofread").getByText("0")).toBeInTheDocument();
    expect(row("GitHub").getAllByTestId("timeline-bar")).toHaveLength(1);
    expect(row("Slack").queryByTestId("timeline-bar")).toBeNull();
    expect(await screen.findByText("Read 14 of 31.")).toBeInTheDocument();
    const panel = within(screen.getByRole("complementary"));
    expect(panel.getByText("model-x")).toBeInTheDocument();
    expect(await panel.findByText(enAgents.runtime_order.where.next_backup)).toBeInTheDocument();
    expect(screen.getByText("Open ORC-118")).toHaveAttribute("href", "/ws/issues/ORC-118");
  });

  const member = { type: "member", name: "Sam" };
  const token = { ...member, credential_type: "pat", client_platform: "cli" };

  it.each([
    ["a web click", { ...member, credential_type: "session_cookie", client_platform: "web" }, "Cancelled by Sam"],
    ["a token with a reason", { ...token, reason: "Maintenance" }, "Stopped by a script using Sam's token · Maintenance"],
    ["a token without a reason", token, "Stopped by a script using Sam's token · no reason given"],
    ["a legacy account stop", member, "Stopped with Sam's account"],
    ["a stop without an actor", undefined, "Cancelled"],
  ] as const)("shows the run status for %s", async (_source, cancelledBy, label) => {
    api.listTasksByIssue.mockResolvedValue([run(FIRST, {
      runtime_id: "rt-cedar",
      status: "cancelled",
      cancelled_by: cancelledBy,
      started_at: "2026-12-31T00:00:00Z",
      completed_at: "2026-12-31T00:01:02Z",
    })]);
    api.listTaskMessages.mockResolvedValue([]);

    renderTimeline(FIRST);

    expect(await screen.findByText(`${label} · 1m 02s`)).toBeInTheDocument();
  });

  it("shows why the selected run moved to another machine", async () => {
    api.listTasksByIssue.mockResolvedValue([run(SECOND, {
      runtime_id: "rt-maple", capacity_spill_from_runtime_id: "rt-cedar",
    })]);
    renderTimeline();
    expect(await screen.findByText("cedar-02 was full. Run moved to maple-01.")).toBeInTheDocument();
  });

  it("reports disk pressure on the source", async () => {
    api.listTasksByIssue.mockResolvedValue([run(SECOND, {
      runtime_id: "rt-maple", capacity_spill_reason: "low_disk", capacity_spill_from_runtime_id: "rt-cedar",
    })]);
    renderTimeline();
    expect(await screen.findByText("cedar-02 was low on disk space. Run moved to maple-01.")).toBeInTheDocument();
  });

  it("shows usage of an unassigned built-in skill to the agent owner", async () => {
    api.listTaskMessages.mockImplementation(async (id: string) => id === FIRST ? [
      call(FIRST, 1, "Skill", 9, { input: { skill: "runtime-local-notes" } }),
      call(FIRST, 2, "Skill", 8, { input: { skill: "removed-skill" } }),
    ] : [
      call(SECOND, 1, "Skill", 1, { input: { skill: "multica-platform" } }),
    ]);
    renderTimeline(SECOND, "issue-1", { ...agent, owner_id: "u-1" });
    expect(await screen.findByText(/Using multica-platform\./)).toBeInTheDocument();
    expect(row("multica-platform").getByText("1")).toBeInTheDocument();
    expect(row("runtime-local-notes").getByText("1")).toBeInTheDocument();
    expect(row("removed-skill").getByText("1")).toBeInTheDocument();
  });

  it("keeps recorded usage of a disabled skill for the agent owner", async () => {
    api.listTaskMessages.mockImplementation(async (id: string) => id === FIRST ? [
      call(FIRST, 1, "Skill", 9, { input: { skill: "release-checklist-multica" } }),
    ] : [
      call(SECOND, 1, "mcp__github__list_pulls", 1),
    ]);
    renderTimeline(SECOND, "issue-1", {
      ...agent,
      owner_id: "u-1",
      skills: [
        { id: "s1", name: "Release checklist", enabled: false },
        { id: "s2", name: "Unused checklist", enabled: false },
      ],
    });
    expect(await screen.findByText("Release checklist")).toBeInTheDocument();
    expect(row("Release checklist").getByText("1")).toBeInTheDocument();
    expect(screen.queryByText("Unused checklist")).toBeNull();
    expect(screen.getByText(/Using GitHub\./)).toBeInTheDocument();
  });

  it("keeps unassigned usage and omits restricted skill rows and the live caption", async () => {
    api.listTaskMessages.mockImplementation(async (id: string) => id === FIRST ? [
      call(FIRST, 1, "Skill", 9, { input: { skill: "changelog" } }),
      call(FIRST, 2, "Skill", 8, { input: { skill: "unlisted-skill" } }),
    ] : [
      call(SECOND, 1, "mcp__github__list_pulls", 2),
      call(SECOND, 2, "Skill", 1, { input: { skill: "proofread-multica" } }),
    ]);
    const viewingAgent = { ...agent, skills: [agent.skills[0]!, { ...agent.skills[1]!, enabled: false, restricted: true }] };
    renderTimeline(SECOND, "issue-1", viewingAgent, false);
    await screen.findByText("changelog");
    expect(row("changelog").getByText("1")).toBeInTheDocument();
    expect(row("unlisted-skill").getByText("1")).toBeInTheDocument();
    expect(row("github").getAllByTestId("timeline-bar")).toHaveLength(1);
    expect(screen.queryByText(/proofread|Using /)).toBeNull();
    expect(api.listAgentMcpServers).not.toHaveBeenCalled();
  });

  it("uses an empty-state message when the run contains only restricted usage", async () => {
    api.listTaskMessages.mockImplementation(async (id: string) => id === FIRST ? [] : [
      call(SECOND, 1, "Skill", 1, { input: { skill: "proofread" } }),
    ]);
    renderTimeline(SECOND, "issue-1", { ...agent, skills: [{ ...agent.skills[1]!, restricted: true }] }, false);
    await screen.findByRole("heading", { name: "Writing the release notes" });
    expect(await within(screen.getByRole("main")).findByText("No skill, tool, or plugin usage to show.")).toBeInTheDocument();
    expect(screen.queryByText(/proofread|Using /)).toBeNull();
  });

  it("folds the unused rows on a phone and puts the note in the page", async () => {
    mobile.current = true;
    renderTimeline();
    const more = await screen.findByRole("button", { name: "2 not used in this run" });
    expect(screen.queryByText("Slack")).toBeNull();
    // jsdom lays nothing out: hold the classes that keep "now" readable beside a long name.
    const lane = within(screen.getByTitle("maple-01, now"));
    expect(lane.getByText("maple-01")).toHaveClass("truncate");
    expect(lane.getByText(text.now)).toHaveClass("shrink-0");
    // Brand text on the tinted lane is under 4.5:1; it takes the colour of the name.
    expect(lane.getByText(text.now)).not.toHaveClass("text-brand");
    for (const target of [more, screen.getByRole("button", { name: "Open ORC-118" })]) expect(target).toHaveClass("max-md:min-h-11", "max-md:min-w-11");
    expect(await within(screen.getByRole("main")).findByText("Read 14 of 31.")).toBeInTheDocument();
    fireEvent.click(more);
    expect(screen.getByText("Slack")).toBeInTheDocument();
  });

  it("gives the retry a full target on a phone", async () => {
    api.listTasksByIssue.mockRejectedValue(new Error("offline"));
    renderTimeline();
    expect(await screen.findByRole("button", { name: enAgents.detail.try_again })).toHaveClass("max-md:min-h-11", "max-md:min-w-11");
  });

  it("says who cleared the log instead of drawing an empty chart", async () => {
    api.listTasksByIssue.mockResolvedValue([run(FIRST, { transcript_purged_at: ago(1), transcript_purged_by: "u-2" })]);
    renderTimeline(FIRST);
    expect(await screen.findByText(/Run log cleared by Sam/)).toBeInTheDocument();
    expect(screen.queryByText("changelog")).toBeNull();
    expect(api.listTaskMessages).not.toHaveBeenCalled();
  });

  it("shows the model an ended run used, not the one the agent has now", async () => {
    api.listTasksByIssue.mockResolvedValue([drained]);
    renderTimeline(FIRST);
    expect(await screen.findByText("model-used")).toBeInTheDocument();
    expect(screen.queryByText("model-x")).toBeNull();
  });

  it("does not count skills as unused when the details are withheld", async () => {
    api.listTaskMessages.mockResolvedValue([call(SECOND, 1, "Bash", 1, { details_hidden: true })]);
    renderTimeline();
    expect(await screen.findByText(enAgents.transcript.tool_details_hidden_title)).toBeInTheDocument();
    expect(row("changelog").getByText("—")).toBeInTheDocument();
  });

  it.each([
    ["the server withheld the details", () => api.listTaskMessages.mockResolvedValue([call(SECOND, 1, "Bash", 1, { details_hidden: true })])],
    ["an earlier log was cleared", () => api.listTasksByIssue.mockResolvedValue([takeover, { ...drained, transcript_purged_at: ago(1), transcript_purged_by: "u-2" }])],
  ])("calls no folded row unused on a phone when %s", async (_name, arrange) => {
    mobile.current = true;
    arrange();
    renderTimeline();
    expect(await screen.findByRole("button", { name: /with no recorded use/ })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /not used/ })).toBeNull();
  });

  it("counts no row of a partly cleared log as zero", async () => {
    api.listTasksByIssue.mockResolvedValue([takeover, { ...drained, transcript_purged_at: ago(1), transcript_purged_by: "u-2" }]);
    renderTimeline();
    expect(await screen.findByText(/Run log cleared by Sam/)).toBeInTheDocument();
    expect(row("changelog").getByText("—")).toBeInTheDocument();
  });

  it("shows nothing of a run whose issue the reader may not open", async () => {
    api.getIssue.mockRejectedValue(new ApiError("issue not found", 404, "Not Found"));
    renderTimeline();
    expect(await screen.findByText(text.not_found)).toBeInTheDocument();
    expect(api.listTaskMessages).not.toHaveBeenCalled();
  });

  it("offers a retry when the log does not load", async () => {
    api.listTaskMessages.mockRejectedValue(new Error("offline"));
    renderTimeline();
    fireEvent.click(await screen.findByRole("button", { name: enAgents.detail.try_again }));
    expect(api.listTaskMessages.mock.calls.length).toBeGreaterThan(2);
  });

  it("explains why a follow-up stays on the original machine", async () => {
    api.listTasksByIssue.mockResolvedValue([run(FIRST, { status: "queued", capacity_spill_reason: "checkout_unverified", started_at: null, completed_at: null })]);
    renderTimeline(FIRST);
    expect(await screen.findByText(text.checkout_unverified)).toBeInTheDocument();
  });
  it("tells a run that has not started from one that does not exist", async () => {
    api.listTasksByIssue.mockResolvedValue([run(FIRST, { status: "queued", started_at: null, completed_at: null })]);
    renderTimeline(FIRST);
    expect(await screen.findByText(text.not_started)).toBeInTheDocument();
  });
});
