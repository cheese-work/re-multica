import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError } from "@multica/core/api";
import { I18nProvider } from "@multica/core/i18n/react";
import { afterEach, expect, it, vi } from "vitest";
import en from "../../locales/en/settings.json";

const fixture = vi.hoisted(() => ({
  get: vi.fn(),
  save: vi.fn(),
  test: vi.fn(),
  list: vi.fn(),
}));

vi.mock("@multica/core/api", async () => ({
  ApiError: (await import("@multica/core/api/errors")).ApiError,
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
const initial = {
  can_manage: true, available: true, configured: false, enabled: false,
  runtime_id: "", revision: 0, active_runs: 0, eligible_runtime_ids: ["claude-fixture"],
};
const configured = { ...initial, configured: true, runtime_id: "claude-fixture", revision: 1 };
const passed = { sonnet_check: "passed", opus_check: "passed", tested_at: "2026-12-29T08:18:00Z" };
const enabled = { ...configured, ...passed, enabled: true };
const runtimes = [
  { id: "claude-fixture", name: "Fixture Claude", provider: "claude", status: "online" },
  { id: "claude-other", name: "Other Claude", provider: "claude", status: "offline" },
];

function button(name: string) {
  return screen.getByRole<HTMLButtonElement>("button", { name });
}

function step(name: string) {
  return within(screen.getByRole("list", { name: copy.setup })).getByRole("button", { name: copy.open_step.replace("{{step}}", name) });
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
  fixture.list.mockResolvedValue([{ id: "claude-fixture", name: "Fixture Claude", provider: "claude", status: "online" }]);
  fixture.save.mockResolvedValueOnce(configured)
    .mockResolvedValueOnce({ ...configured, enabled: true })
    .mockResolvedValueOnce(configured);
  fixture.test.mockImplementation(async () => {
    fixture.get.mockResolvedValue({ ...configured, ...passed });
    return passed;
  });
  show();
  const user = userEvent.setup();
  await screen.findByRole("radio", { name: /Fixture Claude/ });
  await user.click(screen.getByRole("radio", { name: /Fixture Claude/ }));
  await user.click(step(copy.key));
  await user.type(screen.getByLabelText(copy.key, { selector: "input" }), "key-fixture");
  await user.click(screen.getByRole("button", { name: copy.save }));
  await waitFor(() => expect(fixture.save).toHaveBeenLastCalledWith("workspace-fixture", {
    enabled: false, runtime_id: "claude-fixture", credential: "key-fixture", revision: 0,
  }));
  await waitFor(() => expect((screen.getByLabelText(copy.key, { selector: "input" }) as HTMLInputElement).value).toBe(""));
  expect(button(copy.enable).disabled).toBe(true);
  await user.click(button(copy.test));
  await waitFor(() => expect(button(copy.enable).disabled).toBe(false));
  await user.click(button(copy.enable));
  await screen.findByText(copy.on);
  await user.click(screen.getByRole("button", { name: copy.disable }));
  await user.click(button("Confirm disable"));
  await screen.findByText(copy.off);
  expect(fixture.save).toHaveBeenLastCalledWith("workspace-fixture", { enabled: false, revision: 1 });
});

it("cannot submit the unchanged configuration or revoke its active lease from Settings", async () => {
  fixture.get.mockResolvedValue(enabled);
  fixture.list.mockResolvedValue(runtimes);
  show();
  const user = userEvent.setup();
  await screen.findByText(copy.on);
  await user.click(step(copy.key));
  const save = button(copy.save);
  expect(save.disabled).toBe(true);
  await user.click(save);
  fireEvent.submit(save.closest("form")!);
  expect(fixture.save).not.toHaveBeenCalled();
  await user.click(step(copy.test));
  expect(button(copy.test).disabled).toBe(false);
});

it("keeps the unsaved draft after failure and tests only the saved configuration", async () => {
  fixture.get.mockResolvedValue(enabled);
  fixture.list.mockResolvedValue(runtimes);
  fixture.test.mockResolvedValue(passed);
  fixture.save.mockRejectedValueOnce(new Error("fixture")).mockResolvedValueOnce(enabled);
  show();
  const user = userEvent.setup();
  await screen.findByText(copy.on);
  const key = screen.getByLabelText(copy.key, { selector: "input" }) as HTMLInputElement;
  await user.click(button(copy.test));
  await screen.findByText(copy.check_models);
  await user.click(step(copy.key));
  await user.type(key, "new-fixture-key");
  await user.click(step(copy.test));
  expect(button(copy.test).disabled).toBe(true);
  await user.click(button(copy.test));
  expect(fixture.test).toHaveBeenCalledTimes(1);
  await user.click(step(copy.key));
  await user.click(button(copy.save));
  await screen.findByText(copy.save_failed);
  expect(key.value).toBe("new-fixture-key");
  await user.click(step(copy.test));
  expect(button(copy.test).disabled).toBe(true);
  await user.click(step(copy.key));
  await user.click(button(copy.save));
  await screen.findByText("Connection saved.");
  expect(key.value).toBe("");
  expect(screen.getByText(copy.key_saved)).toBeTruthy();
  await user.click(step(copy.test));
  expect(button(copy.test).disabled).toBe(false);
});

it("blocks a stale save after a 409 and retries with the refreshed revision after discard", async () => {
  fixture.get.mockResolvedValueOnce(configured).mockResolvedValue({ ...configured, revision: 2 });
  fixture.list.mockResolvedValue(runtimes);
  fixture.save.mockRejectedValueOnce(new ApiError("Conflict", 409, "Conflict"))
    .mockResolvedValueOnce({ ...configured, revision: 3 });
  show();
  const user = userEvent.setup();
  await screen.findByText(copy.off);
  await user.click(step(copy.key));
  const key = screen.getByLabelText(copy.key, { selector: "input" }) as HTMLInputElement;
  await user.type(key, "stale");
  await user.click(button(copy.save));
  await screen.findByText(copy.changed);
  await waitFor(() => expect(fixture.get).toHaveBeenCalledTimes(2));
  expect(key.value).toBe("stale");
  expect(button(copy.save).disabled).toBe(true);
  fireEvent.submit(button(copy.save).closest("form")!);
  expect(fixture.save).toHaveBeenCalledTimes(1);
  await user.click(button(copy.discard));
  expect(key.value).toBe("");
  expect(screen.queryByText(copy.changed)).toBeNull();
  await user.click(step(copy.key));
  await user.type(key, "replacement");
  await user.click(button(copy.save));
  await screen.findByText(copy.saved);
  expect(fixture.save).toHaveBeenLastCalledWith("workspace-fixture", {
    enabled: false, runtime_id: "claude-fixture", credential: "replacement", revision: 2,
  });
});

it("only lists Claude machines without a profile in the setup list", async () => {
  fixture.get.mockResolvedValue(initial);
  fixture.list.mockResolvedValue([
    ...runtimes,
    { id: "codex", name: "Codex machine", provider: "codex" },
    { id: "gemini", name: "Gemini machine", provider: "gemini" },
    { ...runtimes[0], id: "profile", name: "Profile Claude", profile_id: "custom" },
  ]);
  show();
  await screen.findByRole("radio", { name: /Fixture Claude/ });
  expect(screen.getAllByRole<HTMLInputElement>("radio").map((radio) => radio.value))
    .toEqual(["claude-fixture", "claude-other"]);
});

it("keeps an unavailable machine visible and prevents selecting it", async () => {
  fixture.get.mockResolvedValue(initial);
  fixture.list.mockResolvedValue(runtimes);
  show();
  const other = await screen.findByRole<HTMLInputElement>("radio", { name: /Other Claude/ });
  expect(other.disabled).toBe(true);
  expect(other.closest("label")?.textContent).toContain(copy.offline);
  expect(other.closest("label")?.textContent).toContain(copy.machine_unavailable);
  expect(screen.queryByRole("button", { name: copy.save })).toBeNull();
});

it("guides setup in four steps and keeps the connection off after a partial result", async () => {
  fixture.get.mockResolvedValue({ ...configured, ...passed, opus_check: "model_unavailable" });
  fixture.list.mockResolvedValue(runtimes);
  show();
  await screen.findByText(copy.results.model_unavailable);
  const steps = screen.getByRole("list", { name: copy.setup });
  expect(within(steps).getAllByRole("listitem").map((item) => item.textContent))
    .toEqual([copy.runtime, copy.key, copy.test, copy.enable]);
  expect(within(steps).getByText(copy.test).getAttribute("aria-current")).toBe("step");
  expect(screen.getByText(copy.results.passed)).toBeTruthy();
  expect(button(copy.enable).disabled).toBe(true);
  await userEvent.setup().click(button(copy.enable));
  expect(fixture.save).not.toHaveBeenCalled();
});

it.each(["rate_limited", "gateway_unreachable"] as const)("shows a %s retest while the connection stays on", async (reason) => {
  fixture.get.mockResolvedValue(enabled);
  fixture.list.mockResolvedValue(runtimes);
  fixture.test.mockImplementation(async () => {
    const testedAt = "2026-12-29T08:19:00Z";
    fixture.get.mockResolvedValue({ ...enabled, tested_at: testedAt });
    return { ...passed, opus_check: reason, tested_at: testedAt };
  });
  show();
  const user = userEvent.setup();
  await screen.findByText(copy.on);
  await user.click(button(copy.test));
  await screen.findByText(copy.results[reason]);
  expect(screen.getByText(copy.on)).toBeTruthy();
  expect(screen.queryByText(copy.checks_needed)).toBeNull();
});

it("confirms Disable in place and restores focus on cancel", async () => {
  fixture.get.mockResolvedValue(enabled);
  fixture.list.mockResolvedValue(runtimes);
  show();
  const user = userEvent.setup();
  await screen.findByText(copy.on);
  const disable = button(copy.disable);
  await user.click(disable);
  expect(fixture.save).not.toHaveBeenCalled();
  expect(screen.getByText(copy.disable_impact.replace("{{count}}", "0"))).toBeTruthy();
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

it("explains why the saved machine blocks the Test action", async () => {
  fixture.get.mockResolvedValue({ ...configured, eligible_runtime_ids: [] });
  fixture.list.mockResolvedValue(runtimes);
  show();

  await screen.findByText(copy.check_models);
  const testButton = button(copy.test);
  expect(testButton.disabled).toBe(true);
  expect(screen.getByRole("button", { name: copy.test, description: copy.machine_unavailable })).toBe(testButton);
});

it("gives the setup navigation and its actions distinct accessible names", async () => {
  fixture.get.mockResolvedValue(configured);
  fixture.list.mockResolvedValue(runtimes);
  show();

  await screen.findByText(copy.check_models);
  expect(screen.getAllByRole("button", { name: copy.test })).toHaveLength(1);
  expect(screen.getAllByRole("button", { name: copy.enable })).toHaveLength(1);
  expect(step(copy.test)).toBeTruthy();
  expect(step(copy.enable)).toBeTruthy();
});
