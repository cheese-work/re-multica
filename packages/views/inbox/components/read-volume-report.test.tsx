import { screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { renderWithI18n } from "../../test/i18n";
import { parseReadVolumeReport, ReadVolumeReport } from "./read-volume-report";

vi.mock("@multica/core/paths", () => ({
  useWorkspacePaths: () => ({ settings: () => "/test/settings" }),
}));
vi.mock("../../navigation", () => ({
  AppLink: (props: React.ComponentProps<"a">) => <a {...props} />,
}));

const report = {
  bytes: 92_600_000,
  reads: 176,
  rule: "sudden_spike" as const,
  window_start: "2027-01-02T08:30:00Z",
  alert_time: "2027-01-02T08:34:00Z",
  sign_in: "pat",
  reader_name: "Alex Rivera",
  reader_email: "alex@example.test",
  viewer_is_reader: false,
  routes: [],
};

it.each([
  ["pat", true, /review your personal access tokens/i],
  ["pat", false, /token owner can manage this credential/i],
  ["session_cookie", true, /signing out only clears this browser/i],
  ["session_bearer", false, /ask Alex Rivera whether they made these reads/i],
  ["task_token", true, /not linked to an issue/i],
])("shows recovery for %s when viewer is reader is %s", (sign_in, viewer_is_reader, copy) => {
  renderWithI18n(<ReadVolumeReport report={{ ...report, sign_in, viewer_is_reader, task_id: sign_in === "task_token" ? "run-1" : undefined }} />);
  expect(screen.getByText(copy)).toBeVisible();
  const link = screen.queryByText("Open token settings");
  expect(!!link).toBe(sign_in === "pat" && viewer_is_reader);
  if (link) expect(link).toHaveAttribute("href", "/test/settings?tab=tokens");
});

it("retains the report when token, client and routes are missing", () => {
  const parsed = parseReadVolumeReport(JSON.stringify({ ...report, routes: null, rule: "hard_limit" }));
  expect(parsed).not.toBeNull();
  renderWithI18n(<ReadVolumeReport report={parsed!} />);
  expect(screen.getByText("Hard limit")).toBeVisible();
  expect(screen.getByText("92.6 MB")).toBeVisible();
  expect(screen.getByText("No route breakdown is available.")).toBeVisible();
});

it("returns the legacy fallback for absent or malformed details", () => {
  for (const raw of [undefined, "{}", "invalid JSON"]) {
    expect(parseReadVolumeReport(raw)).toBeNull();
  }
});
