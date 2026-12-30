import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ApiClient, setApiInstance } from "@multica/core/api";
import { renderWithI18n } from "../test/i18n";
import { CliEnrollment } from "./cli-enrollment";

const workspaceId = "11111111-1111-4111-8111-111111111111";
const requestId = "22222222-2222-4222-8222-222222222222";
const workspace = { id: workspaceId, name: "Northstar", slug: "north", created_at: "" };
const machine = { host_label: "build-mac-07", match_code: "K7M2BX4Q" };
const send = vi.fn<typeof fetch>();

beforeEach(() => {
  setApiInstance(new ApiClient("https://example.test"));
  vi.stubGlobal("fetch", send.mockReset());
});
afterEach(() => { vi.unstubAllGlobals(); });

function openLink(id = workspaceId) {
  return renderWithI18n(
    <QueryClientProvider client={new QueryClient()}>
      <CliEnrollment requestId={requestId} workspaceId={id} userId="alex" />
    </QueryClientProvider>,
  );
}

it.each(["approved", "denied"] as const)("sends only an explicit %s decision", async (decision) => {
  send.mockResolvedValueOnce(Response.json([{ ...workspace, id: "other", name: "Other" }, workspace]))
    .mockResolvedValueOnce(Response.json(machine))
    .mockResolvedValueOnce(Response.json({ status: decision }));
  openLink();
  expect(await screen.findByText(machine.match_code)).toBeVisible();
  expect(screen.getByText(machine.host_label)).toBeVisible();
  expect(screen.getByText(workspace.name)).toBeVisible();
  expect(send).toHaveBeenCalledTimes(2);
  fireEvent.click(screen.getByRole("button", { name: decision === "approved" ? "Approve" : "Deny" }));
  expect(await screen.findByText(new RegExp("Request " + decision, "i"))).toBeVisible();
  expect(screen.queryByRole("button")).toBeNull();
  for (const [url, init] of send.mock.calls.slice(1)) {
    expect(init?.method).toBe("POST");
    expect(init?.headers).toMatchObject({ "X-Workspace-ID": workspaceId, "X-Workspace-Slug": "" });
    const path = "https://example.test/api/workspaces/" + workspaceId + "/cli-login-code/enrollment/";
    const inspect = url === path + "inspect";
    expect(url).toBe(path + (inspect ? "inspect" : "decide"));
    expect(JSON.parse(String(init?.body))).toEqual(inspect ? { request_id: requestId } :
      { request_id: requestId, match_code: machine.match_code, decision });
  }
});

it.each([
  [401, /sign in again/i],
  [403, /workspace admin/i],
  [404, /unavailable on this server/i],
  [410, /expired or already used/i],
  [503, /connection/i],
] as const)("provides recovery for %i without a decision", async (status, message) => {
  send.mockResolvedValueOnce(Response.json([workspace]))
    .mockResolvedValueOnce(new Response(null, { status }));
  openLink();
  expect(await screen.findByRole("alert")).toHaveTextContent(message);
  expect(screen.queryByRole("button")).toBeNull();
  expect(send).toHaveBeenCalledTimes(2);
});

it("reports a consumed request on inspect even when the status is 404", async () => {
  send.mockResolvedValueOnce(Response.json([workspace]))
    .mockResolvedValueOnce(Response.json({ error: "enrollment request unavailable" }, { status: 404 }));
  openLink();
  expect(await screen.findByRole("alert")).toHaveTextContent(/expired or already used/i);
});

it.each(["", "unknown"])("never substitutes another workspace for '%s'", async (id) => {
  send.mockResolvedValueOnce(Response.json([workspace]));
  openLink(id);
  expect(await screen.findByRole("alert")).toBeVisible();
  expect(send).toHaveBeenCalledTimes(id ? 1 : 0);
});

it("withholds both actions on malformed machine data", async () => {
  send.mockResolvedValueOnce(Response.json([workspace]))
    .mockResolvedValueOnce(Response.json({ ...machine, match_code: "" }));
  openLink();
  expect(await screen.findByRole("alert")).toBeVisible();
  expect(screen.queryByRole("button")).toBeNull();
});

it.each([
  [() => Response.json({}, { status: 409 }), /expired or already used/i],
  [() => Response.json({ status: "denied" }), /connection/i],
  [() => { throw new TypeError("offline"); }, /connection/i],
] as const)("does not retry or claim success on decision failure %#", async (respond, message) => {
  send.mockResolvedValueOnce(Response.json([workspace]))
    .mockResolvedValueOnce(Response.json(machine))
    .mockImplementationOnce(async () => respond());
  openLink();
  fireEvent.click(await screen.findByRole("button", { name: "Approve" }));
  expect(await screen.findByRole("alert")).toHaveTextContent(message);
  expect(screen.queryByRole("button")).toBeNull();
  expect(send).toHaveBeenCalledTimes(3);
});

it("inspects again after a reload without replaying an uncertain approval", async () => {
  send.mockResolvedValueOnce(Response.json([workspace]))
    .mockResolvedValueOnce(Response.json(machine))
    .mockRejectedValueOnce(new TypeError("connection lost"))
    .mockResolvedValueOnce(Response.json([workspace]))
    .mockResolvedValueOnce(Response.json({ error: "enrollment request unavailable" }, { status: 404 }));
  const first = openLink();
  fireEvent.click(await screen.findByRole("button", { name: "Approve" }));
  expect(await screen.findByRole("alert")).toHaveTextContent(/reload/i);
  first.unmount();
  openLink();
  expect(await screen.findByRole("alert")).toHaveTextContent(/already used/i);
  expect(send.mock.calls.filter(([url]) => String(url).endsWith("/decide"))).toHaveLength(1);
});
