import { I18nProvider } from "@multica/core/i18n/react";
import type { PropsWithChildren } from "react";
import { render as renderWithOptions, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { SandboxReadings } from "./sandbox-reading";

import runtimes from "../../locales/en/runtimes.json";

const render = (ui: React.ReactElement) => renderWithOptions(ui, {
  wrapper: ({ children }: PropsWithChildren) => (
    <I18nProvider locale="en" resources={{ en: { runtimes } }}>{children}</I18nProvider>
  ),
});

const now = 1_900_000_000_000;
const runtime = (state: string, observedAt = now, status = "online", hostMaintenance = false) => ({
  status,
  metadata: { sandbox: { state, observed_at_ms: observedAt, host_maintenance: hostMaintenance } },
});

describe("sandbox readings", () => {
  it("names blocked runtimes on mixed machines and clears stale warnings", () => {
    const blocked = { ...runtime("unknown"), provider: "muse", metadata: {
      sandbox: { state: "unknown", observed_at_ms: now, claim_blocked: true },
    } };
    const entries = [{ runtime: runtime("on") }, { name: "Muse", runtime: blocked }];
    const { rerender } = render(<SandboxReadings scope="machine" compact explainUnknown now={now} entries={entries} />);
    expect(screen.getByText("Sandbox required · Runs blocked")).toBeInTheDocument();
    rerender(<SandboxReadings scope="machine" now={now} entries={entries} />);
    expect(screen.getByText("Muse · Sandbox required · Runs blocked")).toBeInTheDocument();
    rerender(<SandboxReadings scope="machine" now={now + 181_000} entries={entries} />);
    expect(screen.queryByText(/Runs blocked/)).toBeNull();
  });

  it("shows changed machine reports and warns about an ordinary off report", () => {
    const { rerender } = render(<SandboxReadings scope="machine" now={now} entries={[{ runtime: runtime("on") }]} />);
    expect(screen.getByText("Sandbox on")).toBeTruthy();
    rerender(<SandboxReadings scope="machine" now={now} recovery entries={[{ runtime: runtime("off") }]} />);
    expect(screen.getByText("Sandbox off")).toBeTruthy();
    expect(screen.getByText(/sandbox = "on"/)).toBeTruthy();
  });

  it("keeps the Hermes recovery step in a compact mixed reading", () => {
    render(<SandboxReadings scope="machine" now={now} compact explainUnknown entries={[
      { runtime: { status: "online", provider: "claude", metadata: {} } },
      { runtime: { status: "online", provider: "hermes", metadata: {} } },
    ]} />);
    expect(screen.getByText("Mixed sandbox states")).toBeInTheDocument();
    expect(screen.getByText("Hermes does not report sandbox status. Check it on the machine.")).toBeInTheDocument();
  });

  it("keeps maintenance, stale, offline and missing reports distinct", () => {
    render(<SandboxReadings scope="agent" now={now} entries={[
      { name: "Cedar", runtime: runtime("on") },
      { name: "Birch", runtime: runtime("off", now, "online", true) },
      { name: "Maple", runtime: runtime("off", now - 181_000) },
      { name: "Ash", runtime: runtime("on", now, "offline") },
      { name: "Elm" },
    ]} />);
    expect(screen.getByText("Mixed sandbox states")).toBeTruthy();
    expect(screen.getByText("Cedar · In sandbox")).toBeTruthy();
    expect(screen.getByText("Birch · Host maintenance, outside sandbox")).toBeTruthy();
    for (const name of ["Maple", "Ash", "Elm"]) {
      expect(screen.getByText(name + " · Sandbox unknown")).toBeTruthy();
    }
  });
});
