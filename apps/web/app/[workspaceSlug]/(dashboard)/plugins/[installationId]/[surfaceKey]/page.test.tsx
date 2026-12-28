import { act, render, screen } from "@testing-library/react";
import { Suspense } from "react";
import { expect, it, vi } from "vitest";
import WorkspacePluginPage from "./page";

const fixture = vi.hoisted(() => ({
  status: "loading",
  surface: { key: "metrics", name: "Delivery metrics" },
}));

vi.mock("@multica/core/config", () => ({
  useConfigStore: (select: (state: { configStatus: string }) => boolean) => select({ configStatus: fixture.status }),
}));

vi.mock("@multica/views/plugins", () => ({
  usePluginSurfaces: () => ({
    wsId: "workspace-1",
    pending: false,
    surfaces: fixture.status === "ready"
      ? [{ installation: { id: "fixture" }, surface: fixture.surface }]
      : [],
  }),
  PluginSurfaceFrame: () => <iframe title="Fixture surface" />,
}));

vi.mock("next/navigation", () => ({
  notFound: () => { throw new Error("not found"); },
}));

it("waits for the plugin flag before selecting a workspace surface", async () => {
  const params = Promise.resolve({ installationId: "fixture", surfaceKey: "metrics" });
  const route = () => (
    <Suspense fallback={null}>
      <WorkspacePluginPage params={params} />
    </Suspense>
  );
  const view = render(route());
  await act(async () => { await params; });
  expect(screen.queryByTitle("Fixture surface")).toBeNull();

  fixture.status = "ready";
  view.rerender(route());
  expect(screen.getByRole("heading", { name: "Delivery metrics" })).toBeVisible();
  expect(screen.getByTitle("Fixture surface")).toBeVisible();
});
