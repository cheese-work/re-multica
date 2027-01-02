import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import enRuntimes from "../../locales/en/runtimes.json";
import { HostHistory } from "./host-metrics";

vi.mock("@multica/core/auth", () => ({
  useAuthStore: (select: (state: unknown) => unknown) => select({ user: { id: "user-1" } }),
}));

function renderHistory(gauges: Record<string, number>) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  client.setQueryData(["host-metrics", "ws", "user-1", "machine", "1h"], [
    { at: "2026-12-30T08:00:00Z", gauges },
  ]);
  render(
    <I18nProvider resources={{ en: { runtimes: enRuntimes } }} locale="en">
      <QueryClientProvider client={client}>
        <HostHistory workspace="ws" machine="machine" />
      </QueryClientProvider>
    </I18nProvider>,
  );
}

describe("HostHistory", () => {
  beforeEach(() => {
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 760, 224));
  });
  afterEach(() => vi.restoreAllMocks());

  it("keeps temperature and utilization on independently selectable axes", async () => {
    renderHistory({ host_cpu_percent: 45, host_gpu_temperature_celsius: 62 });

    const chart = screen.getByRole("region", { name: "Host history" });
    const cpu = within(chart).getByRole("button", { name: "CPU" });
    const temperature = within(chart).getByRole("button", { name: "GPU °C" });
    expect(cpu).toHaveAttribute("aria-pressed", "true");
    expect(within(chart).getByText("100%")).toBeInTheDocument();
    expect(within(chart).queryByText(/^[0-9]+°C$/)).not.toBeInTheDocument();

    fireEvent.click(temperature);

    expect(cpu).toHaveAttribute("aria-pressed", "false");
    expect(temperature).toHaveAttribute("aria-pressed", "true");
    expect(await within(chart).findAllByText(/^[0-9]+°C$/)).not.toHaveLength(0);
    expect(within(chart).queryByText("100%")).not.toBeInTheDocument();
  });

  it("offers only metrics recorded in the selected range", () => {
    renderHistory({ host_disk_total_bytes: 100, host_disk_free_bytes: 40 });

    expect(screen.getByRole("button", { name: "Disk" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.queryByRole("button", { name: "CPU" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /GPU|VRAM/ })).not.toBeInTheDocument();
  });
});
