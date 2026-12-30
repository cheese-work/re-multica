import { expect, test } from "@playwright/test";
import { API_BASE, TestApiClient } from "./fixtures";

test("an open agent reloads skill bindings and metadata from ID-only events", async ({ page, request }) => {
  const api = new TestApiClient();
  const run = `${Date.now()}-${process.pid}`;
  await api.login(`skill-realtime-${run}@localhost`, "Skill realtime owner");
  const workspace = await api.ensureWorkspace("Skill realtime", `skill-realtime-${run}`);
  try {
    await api.markUserOnboarded();
    const token = api.getToken();
    const headers = {
      Authorization: `Bearer ${token}`,
      "X-Workspace-ID": workspace.id,
    };
    const runtime = await api.seedRuntime("Skill realtime runtime");
    const agentResponse = await request.post(`${API_BASE}/api/agents`, {
      headers,
      data: { name: "Skill realtime agent", runtime_id: runtime },
    });
    await expect(agentResponse).toBeOK();
    const { id: agentId } = await agentResponse.json();

    const skillName = "realtime-fixture-skill";
    const originalDescription = "Original skill description";
    const skillResponse = await request.post(`${API_BASE}/api/skills`, {
      headers,
      data: { name: skillName, description: originalDescription, content: "Fixture body" },
    });
    await expect(skillResponse).toBeOK();
    const { id: skillId } = await skillResponse.json();

    await page.addInitScript((value) => {
      localStorage.setItem("multica_token", value!);
      localStorage.setItem("multica:chat:isOpen", "false");
    }, token);
    const received: Array<{ type: string; payload?: unknown }> = [];
    page.on("websocket", (socket) => {
      if (new URL(socket.url()).searchParams.get("workspace_slug") !== workspace.slug) return;
      socket.on("framereceived", ({ payload }) => {
        received.push(JSON.parse(payload.toString()));
      });
    });

    await page.goto(`/${workspace.slug}/agents/${agentId}?view=skills`);
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByText("No skills assigned")).toBeVisible();
    await expect.poll(() => received.some((frame) => frame.type === "auth_ack")).toBe(true);

    // Use the API from outside the open page, so the page can only learn
    // about the change through its WebSocket and the resulting HTTP refetch.
    const agentPath = `/api/agents/${agentId}`;
    const waitForAgentRefetch = () => page.waitForResponse((response) =>
      new URL(response.url()).pathname === agentPath && response.request().method() === "GET" && response.ok());
    const bindingRefetch = waitForAgentRefetch();
    const bindingResponse = await request.put(`${API_BASE}${agentPath}/skills`, {
      headers,
      data: { skill_ids: [skillId] },
    });
    await expect(bindingResponse).toBeOK();
    await expect.poll(() => received.find((frame) =>
      frame.type === "agent:status")?.payload).toEqual({ agent_id: agentId });
    expect((await (await bindingRefetch).json()).skills).toEqual(
      expect.arrayContaining([expect.objectContaining({ id: skillId })]),
    );
    await expect(dialog.getByRole("button", { name: `${skillName} ${originalDescription}`, exact: true })).toBeVisible();

    const description = "Updated skill description";
    const metadataRefetch = waitForAgentRefetch();
    const update = await request.put(`${API_BASE}/api/skills/${skillId}`, {
      headers,
      data: { description },
    });
    await expect(update).toBeOK();
    await expect.poll(() => received.find((frame) =>
      frame.type === "skill:updated")?.payload).toEqual({ skill_id: skillId });
    expect((await (await metadataRefetch).json()).skills).toEqual(
      expect.arrayContaining([expect.objectContaining({ id: skillId, description })]),
    );
    await expect(dialog.getByRole("button", { name: `${skillName} ${description}`, exact: true })).toBeVisible();
  } finally {
    await api.deleteWorkspace();
  }
});
