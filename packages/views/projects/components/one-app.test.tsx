import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ApiClient, setApiInstance } from "@multica/core/api";
import { EMPTY_PROJECT } from "@multica/core/api/schemas";
import { renderWithI18n } from "../../test/i18n";
import { OneApp } from "./one-app";

vi.mock("@multica/core/auth", () => ({ useAuthStore: () => "mira" }));
const sample = {
  project_id: "p", name: "Sample App", viewer_id: "mira", view_as: null,
  people: [{ id: "mira", name: "Mira Chen", kind: "person" }, { id: "patch", name: "Patch", kind: "agent" }],
  sources: [{ id: "repo", workspace_id: "ws", project_id: "p", resource_type: "github_repo", label: null, resource_ref: { url: "https://github.com/example/sample.git" } }],
};
const project = { ...EMPTY_PROJECT, id: "p", workspace_id: "ws", visibility: "private" as const, title: sample.name };
function show() {
  setApiInstance(new ApiClient("https://api.example.test"));
  const client = new QueryClient();
  renderWithI18n(<QueryClientProvider client={client}><OneApp project={project} /></QueryClientProvider>);
  return client;
}
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("uses the same room for source details, the list and the map", async () => {
  const user = userEvent.setup();
  const fetch = vi.fn().mockResolvedValueOnce(Response.json(sample));
  vi.stubGlobal("fetch", fetch);
  show();
  expect(fetch).not.toHaveBeenCalled();
  await user.click(screen.getByRole("button", { name: "One app" }));
  const panel = within(await screen.findByRole("dialog"));
  expect(await panel.findAllByText("Mira Chen")).toHaveLength(2);
  expect(panel.queryByText(/GA4|Numbers|View as/)).toBeNull();
  await user.click(panel.getAllByRole("button", { name: /example/ })[0]!);
  expect(panel.getByRole("status").textContent).toContain("Mira Chen");
  expect(panel.getByRole("status").textContent).toContain("Patch");
  await user.click(panel.getAllByRole("button", { name: /Patch/ })[1]!);
  expect(panel.getAllByRole("button", { pressed: true })).toHaveLength(2);
  await user.click(panel.getByRole("button", { name: "Clear focus" }));
  expect(panel.queryByRole("button", { pressed: true })).toBeNull();
});

it("drops stale data on refusal and retries with fresh room data", async () => {
  const user = userEvent.setup();
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(Response.json(sample))
    .mockResolvedValueOnce(new Response(null, { status: 404 }))
    .mockResolvedValueOnce(Response.json({ ...sample, sources: [] })));
  const client = show();
  await user.click(screen.getByRole("button", { name: "One app" }));
  await screen.findAllByText("Mira Chen");
  await client.invalidateQueries({ queryKey: ["projects", "ws", "detail", "p"] });
  await screen.findByRole("alert");
  expect(screen.queryByText("Mira Chen")).toBeNull();
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await screen.findByText("No repositories or local folders yet.");
  expect(screen.queryByText(/GA4|Numbers/)).toBeNull();
});

it("navigates crowded maps in batches and hides the list while offline", async () => {
  const user = userEvent.setup();
  const people = Array.from({ length: 7 }, (_, i) => ({ id: String(i), kind: "person", name: "Member " + i }));
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(Response.json({ ...sample, people })));
  show();
  await user.click(screen.getByRole("button", { name: "One app" }));
  const last = await screen.findByRole("button", { name: /Member 6/ });
  await user.click(last);
  expect(screen.getAllByText("Member 6")).toHaveLength(2);
  await user.click(screen.getByRole("button", { name: "1–6" }));
  expect(screen.getAllByText("Member 6")).toHaveLength(1);
  const online = vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
  try {
    act(() => { window.dispatchEvent(new Event("offline")); });
    await screen.findByRole("alert");
    expect(screen.queryByText("Member 6")).toBeNull();
  } finally {
    online.mockRestore();
  }
});

it("renders only the selected person's intersected map, retries offline and exits", async () => {
  const user = userEvent.setup();
  const normal = {
    ...sample, can_view_as: true,
    people: [...sample.people, { id: "niko", name: "Niko Ellis", kind: "person" }],
  };
  const preview = { ...normal, view_as: "niko", people: normal.people.filter((p) => p.kind === "person") };
  let refused = false;
  const fetch = vi.fn(async (url: string) => {
    const target = new URL(url).searchParams.get("view_as");
    return target ? (refused ? new Response(null, { status: 403 }) : Response.json(preview)) : Response.json(normal);
  });
  vi.stubGlobal("fetch", fetch);
  show();
  await user.click(screen.getByRole("button", { name: "One app" }));
  await user.click(await screen.findByRole("button", { name: "View as" }));
  const search = screen.getByRole("searchbox", { name: "Search people" });
  expect(search).toHaveFocus();
  expect(screen.getByRole("button", { name: "Mira Chen (you)" })).toBeVisible();
  await user.type(search, "Niko");
  await user.keyboard("{Escape}");
  expect(search).toHaveValue("");
  await user.click(screen.getByRole("button", { name: "Niko Ellis" }));
  await screen.findByText("Some access may be hidden.");
  expect(screen.getByText(/Viewing as Niko Ellis/)).toHaveFocus();
  expect(screen.queryByText(/Numbers|GA4|Patch/)).toBeNull();
  expect(fetch.mock.calls.at(-1)?.[0]).toContain("view_as=niko");

  const online = vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
  act(() => window.dispatchEvent(new Event("offline")));
  expect(await screen.findByRole("alert")).toBeVisible();
  expect(screen.queryByText("Mira Chen")).toBeNull();
  expect(screen.getByRole("button", { name: "Retry" })).toBeVisible();
  refused = true;
  online.mockRestore();
  await user.click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByRole("alert")).toBeVisible();
  expect(screen.queryByText("Mira Chen")).toBeNull();
  await user.click(screen.getByRole("button", { name: "Exit view" }));
  expect(await screen.findByRole("button", { name: "View as" })).toHaveFocus();
  expect(screen.getAllByText("Patch")).toHaveLength(2);
});
