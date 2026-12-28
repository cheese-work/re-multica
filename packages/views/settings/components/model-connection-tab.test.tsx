import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nProvider } from "@multica/core/i18n/react";
import { afterEach, expect, it, vi } from "vitest";
import en from "../../locales/en/settings.json";

const fixture = vi.hoisted(() => ({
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
vi.mock("./settings-layout", () => ({
  SettingsTab: ({ title, children }: { title: ReactNode; children: ReactNode }) => <section><h1>{title}</h1>{children}</section>,
  SettingsReadOnlyNotice: () => <p>Read only</p>,
  SettingsCard: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}));

import { ModelConnectionTab } from "./model-connection-tab";

const copy = en.model_connections;
const initial = { can_manage: true, available: true, configured: false, enabled: false, runtime_id: "" };
const configured = { ...initial, configured: true, runtime_id: "claude-fixture" };
const enabled = { ...configured, enabled: true };
const runtimes = [
  { id: "claude-fixture", name: "Fixture Claude", provider: "claude" },
  { id: "claude-other", name: "Other Claude", provider: "claude" },
];

function button(name: string) {
  return screen.getByRole("button", { name, exact: true }) as HTMLButtonElement;
}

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
  await user.click(button("Confirm disable"));
  await screen.findByText(copy.disabled);
  expect(fixture.save).toHaveBeenLastCalledWith("workspace-fixture", { enabled: false });
});

it("cannot submit the unchanged configuration or revoke its active lease from Settings", async () => {
  fixture.get.mockResolvedValue(enabled);
  fixture.list.mockResolvedValue(runtimes);
  show();
  const user = userEvent.setup();
  await screen.findByRole("option", { name: "Fixture Claude" });
  const save = button(copy.save);
  expect(save.disabled).toBe(true);
  await user.click(save);
  fireEvent.submit(save.closest("form")!);
  expect(fixture.save).not.toHaveBeenCalled();
  expect(button(copy.test).disabled).toBe(false);
});

it("keeps the unsaved draft after failure and tests only the saved configuration", async () => {
  fixture.get.mockResolvedValue(enabled);
  fixture.list.mockResolvedValue(runtimes);
  fixture.test.mockResolvedValue(true);
  fixture.save.mockRejectedValueOnce(new Error("fixture")).mockResolvedValueOnce(enabled);
  show();
  const user = userEvent.setup();
  await screen.findByRole("option", { name: "Fixture Claude" });
  const key = screen.getByLabelText(copy.key) as HTMLInputElement;
  await user.click(button(copy.test));
  await screen.findByText(copy.test_passed);
  await user.type(key, "new-fixture-key");
  expect(button(copy.test).disabled).toBe(true);
  expect(screen.queryByText(copy.test_passed)).toBeNull();
  await user.click(button(copy.test));
  expect(fixture.test).toHaveBeenCalledTimes(1);
  await user.click(button(copy.save));
  await screen.findByText(copy.save_failed);
  expect(key.value).toBe("new-fixture-key");
  expect(button(copy.test).disabled).toBe(true);
  await user.click(button(copy.save));
  await screen.findByText("Connection saved.");
  expect(key.value).toBe("");
  expect(screen.getByText("A key is saved.")).toBeTruthy();
  expect(button(copy.test).disabled).toBe(false);
});

it("announces when saving a changed runtime turns off the default", async () => {
  fixture.get.mockResolvedValue(enabled);
  fixture.list.mockResolvedValue(runtimes);
  fixture.save.mockResolvedValue({ ...configured, runtime_id: "claude-other" });
  show();
  const user = userEvent.setup();
  await screen.findByRole("option", { name: "Other Claude" });
  await user.selectOptions(screen.getByLabelText(copy.runtime), "claude-other");
  expect(button(copy.test).disabled).toBe(true);
  expect(button(copy.save).disabled).toBe(true);
  await user.type(screen.getByLabelText(copy.key), "key-other");
  await user.click(button(copy.save));
  await screen.findByText("Runtime saved. Multica is off until you enable the connection again.");
  expect(fixture.save).toHaveBeenLastCalledWith("workspace-fixture", {
    enabled: false, runtime_id: "claude-other", credential: "key-other",
  });
});

it("confirms Disable in place and restores focus on cancel", async () => {
  fixture.get.mockResolvedValue(enabled);
  fixture.list.mockResolvedValue(runtimes);
  show();
  const user = userEvent.setup();
  await screen.findByRole("option", { name: "Fixture Claude" });
  const disable = button(copy.disable);
  await user.click(disable);
  expect(fixture.save).not.toHaveBeenCalled();
  expect(screen.getByText("Running tasks will lose access to the Multica model connection.")).toBeTruthy();
  const cancel = button("Keep enabled");
  expect(document.activeElement).toBe(cancel);
  await user.click(cancel);
  expect(document.activeElement).toBe(disable);
  expect(fixture.save).not.toHaveBeenCalled();
  await user.click(disable);
  await user.keyboard("{Escape}");
  expect(document.activeElement).toBe(disable);
  expect(screen.queryByRole("button", { name: "Confirm disable" })).toBeNull();
});

it("keeps the connector and controls out of the member view", async () => {
  fixture.get.mockResolvedValue({ can_manage: false });
  show();
  expect(await screen.findByText("Read only")).toBeTruthy();
  expect(screen.queryByRole("button", { name: copy.test })).toBeNull();
  expect(fixture.list).not.toHaveBeenCalled();
});
