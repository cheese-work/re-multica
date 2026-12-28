import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nProvider } from "@multica/core/i18n/react";
import { afterEach, expect, it, vi } from "vitest";
import en from "../../locales/en/settings.json";

const fixture = vi.hoisted(() => ({
  role: "owner",
  get: vi.fn(),
  save: vi.fn(),
  test: vi.fn(),
  list: vi.fn(),
}));

vi.mock("@multica/core/api", () => ({
  api: {
    getModelConnection: fixture.get,
    saveModelConnection: fixture.save,
    testModelConnection: fixture.test,
    listRuntimes: fixture.list,
  },
}));
vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "workspace-fixture", slug: "fixture" }),
}));
vi.mock("@multica/core/permissions", () => ({
  useCurrentMember: () => ({ role: fixture.role }),
}));
vi.mock("./settings-layout", () => ({
  SettingsTab: ({ title, children }: { title: ReactNode; children: ReactNode }) => <section><h1>{title}</h1>{children}</section>,
  SettingsReadOnlyNotice: () => <p>Read only</p>,
  SettingsCard: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}));

import { ModelConnectionTab } from "./model-connection-tab";

const copy = en.model_connections;
const initial = { available: true, configured: false, enabled: false, runtime_id: "" };
const configured = { ...initial, configured: true, runtime_id: "claude-fixture" };

function show() {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <I18nProvider locale="en" resources={{ en: { settings: en } }}>
        <ModelConnectionTab />
      </I18nProvider>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.resetAllMocks();
  fixture.role = "owner";
});

it("saves a write-only key, tests it, enables the default and disables it", async () => {
  fixture.get.mockResolvedValue(initial);
  fixture.list.mockResolvedValue([{ id: "claude-fixture", name: "Fixture Claude", provider: "claude" }]);
  fixture.save.mockResolvedValueOnce(configured)
    .mockResolvedValueOnce({ ...configured, enabled: true })
    .mockResolvedValueOnce(configured);
  fixture.test.mockResolvedValue(true);
  show();
  const user = userEvent.setup();
  await screen.findByRole("option", { name: "Fixture Claude" });
  await user.selectOptions(screen.getByRole("combobox", { name: copy.runtime }), "claude-fixture");
  await user.type(screen.getByLabelText(copy.key), "key-fixture");
  await user.click(screen.getByRole("button", { name: copy.save }));
  await waitFor(() => expect(fixture.save).toHaveBeenLastCalledWith("workspace-fixture", {
    enabled: false, runtime_id: "claude-fixture", credential: "key-fixture",
  }));
  await waitFor(() => expect((screen.getByLabelText(copy.key) as HTMLInputElement).value).toBe(""));
  await user.click(screen.getByRole("button", { name: copy.test }));
  await screen.findByText(copy.test_passed);
  await user.click(screen.getByRole("button", { name: copy.enable }));
  await screen.findByText(copy.enabled);
  await user.click(screen.getByRole("button", { name: copy.disable }));
  await screen.findByText(copy.disabled);
  expect(fixture.save).toHaveBeenLastCalledWith("workspace-fixture", { enabled: false });
});

it("keeps the connector and controls out of the member view", () => {
  fixture.role = "member";
  show();
  expect(screen.getByText("Read only")).toBeTruthy();
  expect(screen.queryByRole("button", { name: copy.test })).toBeNull();
  expect(fixture.get).not.toHaveBeenCalled();
});
