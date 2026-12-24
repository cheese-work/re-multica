import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useWorkspacePresencePrefetch } from "@multica/core/agents";
import { I18nProvider } from "@multica/core/i18n/react";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import type { AgentRuntime } from "@multica/core/types";
import enCommon from "../../locales/en/common.json";
import enLayout from "../../locales/en/layout.json";
import enRuntimes from "../../locales/en/runtimes.json";
import { RuntimeDetailPage } from "./runtime-detail-page";
import { RuntimeSettingsPage } from "./runtime-settings-page";
import { RuntimesPage } from "./runtimes-page";

const WS = "ws-test";
const { listRuntimes } = vi.hoisted(() => ({ listRuntimes: vi.fn() }));

vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-test" }));
vi.mock("@multica/core/auth", () => ({
  useAuthStore: (select: (state: unknown) => unknown) =>
    select({ isLoading: false, user: { id: "user-1" } }),
}));
vi.mock("@multica/core/paths", () => ({
  useWorkspacePaths: () => ({ runtimes: () => "/runtimes", runtimeDetail: (id: string) => `/runtimes/${id}` }),
  useRequiredWorkspaceSlug: () => "workspace-test",
}));
vi.mock("@multica/core/realtime", () => ({ useWSEvent: vi.fn() }));
vi.mock("@multica/core/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/api")>()),
  // Every other query stays pending: only the runtime list matters here.
  api: new Proxy({}, { get: (_, name) => (name === "listRuntimes" ? listRuntimes : () => new Promise(() => {})) }),
}));
vi.mock("../../navigation", () => ({
  AppLink: ({ href, children }: { href: string; children: ReactNode }) => <a href={href}>{children}</a>,
  rowLinkInteractiveProps: {},
  useNavigation: () => ({ push: vi.fn(), replace: vi.fn() }),
  useIntentNavigate: () => vi.fn(),
  useRowLink: () => () => ({}),
}));

const runtime = {
  id: "rt-1",
  workspace_id: WS,
  daemon_id: "daemon-1",
  name: "Claude",
  runtime_mode: "local",
  provider: "claude",
  status: "online",
  metadata: {},
  daemon_slots: { max: 10, active: 1 },
} as unknown as AgentRuntime;

function PresenceOnly() {
  useWorkspacePresencePrefetch(WS);
  return null;
}

// The runtime list is subscribed to on every page; only the pages that show
// daemon slots may poll it.
describe("daemon slots polling", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    listRuntimes.mockReset().mockResolvedValue([runtime]);
  });
  afterEach(() => vi.useRealTimers());

  it.each([
    ["the runtimes list", <RuntimesPage key="list" />, 1],
    ["a machine page", <RuntimeDetailPage key="machine" runtimeId="other" />, 1],
    ["a runtime page", <RuntimeSettingsPage key="runtime" machineId="other" runtimeId="other" />, 1],
    ["any other page", <PresenceOnly key="presence" />, 0],
  ])("polls only where slots are shown: %s", async (_, page, calls) => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    qc.setQueryData(runtimeListOptions(WS).queryKey, [runtime]);
    render(
      <QueryClientProvider client={qc}>
        <I18nProvider locale="en" resources={{ en: { common: enCommon, layout: enLayout, runtimes: enRuntimes } }}>
          {page}
        </I18nProvider>
      </QueryClientProvider>,
    );
    await act(() => vi.advanceTimersByTimeAsync(31_000));
    expect(listRuntimes).toHaveBeenCalledTimes(calls);
  });
});
