import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ApiClient, setApiInstance } from "@multica/core/api";
import { configStore } from "@multica/core/config";
import { COMPOSIO_MCP_APPS_FLAG } from "@multica/core/feature-flags";
import type { PropsWithChildren } from "react";
import { useAppsAvailable } from "./use-apps-available";

const overview = { catalog_mode: "all", can_manage: true, team: [], personal: [], agent_apps: [] };

function mockEndpoints(appsResponse = Response.json(overview)) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const path = new URL(String(input), "http://localhost").pathname;
    if (path === "/api/apps") return appsResponse;
    if (path === "/api/integrations/composio/toolkits") {
      return Response.json({ code: "composio_not_configured", error: "Composio is not configured" }, { status: 403 });
    }
    throw new Error(`Unexpected request: ${path}`);
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

function renderAvailability() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return { ...renderHook(() => useAppsAvailable("workspace-1"), { wrapper }), client };
}

beforeEach(() => {
  setApiInstance(new ApiClient("http://localhost"));
  configStore.getState().setFeatureFlags({ [COMPOSIO_MCP_APPS_FLAG]: true });
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("Connected Apps availability", () => {
  it("offers Apps when the Apps API answers and Composio is unconfigured", async () => {
    const fetchMock = mockEndpoints();
    const { result } = renderAvailability();

    await waitFor(() => expect(result.current).toBe(true));
    expect(fetchMock).toHaveBeenCalledExactlyOnceWith("http://localhost/api/apps", expect.anything());
  });

  it("waits for the Apps API and hides Apps when the service is unconfigured", async () => {
    mockEndpoints(Response.json({ code: "apps_not_configured" }, { status: 403 }));
    const { result } = renderAvailability();

    expect(result.current).toBeUndefined();
    await waitFor(() => expect(result.current).toBe(false));
  });

  it("hides Apps when the Apps API denies workspace access", async () => {
    mockEndpoints(Response.json({ error: "insufficient permissions" }, { status: 403 }));
    const { result } = renderAvailability();

    await waitFor(() => expect(result.current).toBe(false));
  });

  it("keeps Apps visible when a refresh fails transiently", async () => {
    const fetchMock = mockEndpoints();
    const { result, client } = renderAvailability();
    await waitFor(() => expect(result.current).toBe(true));

    fetchMock.mockResolvedValue(Response.json({ error: "Unavailable" }, { status: 503 }));
    await act(async () => { await client.refetchQueries(); });

    expect(result.current).toBe(true);
  });

  it("hides Apps without a request when the flag is off", async () => {
    configStore.getState().setFeatureFlags({ [COMPOSIO_MCP_APPS_FLAG]: false });
    const fetchMock = mockEndpoints();
    const { result, client } = renderAvailability();

    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(result.current).toBe(false);
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
