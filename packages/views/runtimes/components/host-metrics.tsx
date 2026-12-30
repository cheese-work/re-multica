import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Line, LineChart, XAxis, YAxis } from "recharts";
import { api } from "@multica/core/api";
import { useAuthStore } from "@multica/core/auth";
import { Button } from "@multica/ui/components/ui/button";
import { ChartContainer, ChartLegend, ChartLegendContent, ChartTooltip, ChartTooltipContent } from "@multica/ui/components/ui/chart";
import { useT, useTimeAgo } from "../../i18n";

type Point = Awaited<ReturnType<typeof api.getRuntimeHostMetrics>>[number];
type Range = "1h" | "24h" | "7d";
export function useHostMetrics(workspace: string, enabled: boolean, machine?: string, range?: Range) {
  const user = useAuthStore((state) => state.user?.id);
  const query = useQuery({
    queryKey: ["host-metrics", workspace, user, machine, range],
    queryFn: () => api.getRuntimeHostMetrics(machine, range),
    enabled: enabled && !!workspace && !!user,
    refetchInterval: (query) => query.state.status === "success" ? 30_000 : false,
    retry: false,
  });
  return enabled && query.isSuccess ? query.data : undefined;
}

const percent = (used = NaN, total = NaN) =>
  total > 0 && used >= 0 && used <= total ? 100 * used / total : null;

function readings(gauges: Point["gauges"]) {
  const ram = (gauges.host_memory_total_bytes ?? NaN) - (gauges.host_memory_available_bytes ?? NaN);
  const disk = (gauges.host_disk_total_bytes ?? NaN) - (gauges.host_disk_free_bytes ?? NaN);
  return [
    { name: "CPU", value: percent(gauges.host_cpu_percent, 100) },
    { name: "RAM", value: percent(ram, gauges.host_memory_total_bytes), used: ram, total: gauges.host_memory_total_bytes },
    { name: "Disk", value: percent(disk, gauges.host_disk_total_bytes), used: disk, total: gauges.host_disk_total_bytes },
    { name: "GPU", value: percent(gauges.host_gpu_percent, 100), used: gauges.host_gpu_memory_used_bytes, total: gauges.host_gpu_memory_total_bytes, temperature: gauges.host_gpu_temperature_celsius },
  ];
}

const gib = (bytes: number) => (bytes / 2 ** 30).toLocaleString(undefined, { maximumFractionDigits: 1 });
export function HostReadings({ sample, online, now }: { sample?: Point; online: boolean; now: number }) {
  const timeAgo = useTimeAgo();
  const { t } = useT("runtimes");
  if (!sample) return <span className="text-caption text-muted-foreground">{t(($) => $.host.no_sample)}</span>;
  const status = !online ? t(($) => $.host.offline) : now - Date.parse(sample.at) > 150_000 ? t(($) => $.host.stale) : t(($) => $.host.live);
  return (
    <div className="mt-1 text-caption text-muted-foreground">
      <div>{status} · {timeAgo(sample.at)}</div>
      <div className="flex flex-wrap gap-x-3 gap-y-1">
        {readings(sample.gauges).filter(({ name, value }) => name !== "GPU" || value !== null).map(({ name, value, used, total, temperature }) => (
          <div key={name}>
            <div>{name} {value === null ? t(($) => $.host.not_measured) : `${Math.round(value)}%`}</div>
            {value !== null && <meter min={0} max={100} value={value} aria-label={t(($) => $.host.usage, { name })} className="block h-2 w-16" />}
            {value !== null && used !== undefined && total !== undefined && <div>{t(($) => $.host.capacity, { used: gib(used), total: gib(total) })}</div>}
            {temperature !== undefined && <div>{t(($) => $.host.temperature, { value: temperature })}</div>}
          </div>
        ))}
      </div>
    </div>
  );
}

const chartSeries = {
  CPU: { label: "CPU", color: "var(--chart-1)" },
  RAM: { label: "RAM", color: "var(--chart-2)" },
  Disk: { label: "Disk", color: "var(--chart-3)" },
  GPU: { label: "GPU", color: "var(--chart-4)" },
  "GPU memory": { label: "GPU memory", color: "var(--chart-5)" },
  "GPU temperature": { label: "GPU temperature", color: "var(--chart-1)" },
};

export function HostHistory({ workspace, machine }: { workspace: string; machine: string }) {
  const { t } = useT("runtimes");
  const [range, setRange] = useState<Range>("1h");
  const points = useHostMetrics(workspace, true, machine, range);
  const data = (points ?? []).flatMap((point, index) => {
    const timestamp = Date.parse(point.at);
    const [cpu, ram, disk, gpu] = readings(point.gauges);
    const previous = points?.[index - 1];
    const gap = previous && timestamp - Date.parse(previous.at) > (range === "1h" ? 2 : 20) * 60_000;
    const entry = { timestamp, CPU: cpu?.value, RAM: ram?.value, Disk: disk?.value, GPU: gpu?.value,
      "GPU memory": percent(gpu?.used ?? NaN, gpu?.total ?? NaN), "GPU temperature": gpu?.temperature };
    return gap ? [{ timestamp: timestamp - 1, CPU: null, RAM: null, Disk: null, GPU: null,
      "GPU memory": null, "GPU temperature": null }, entry] : [entry];
  });
  const series = Object.keys(chartSeries).filter((name) =>
    data.some((point) => point[name as keyof typeof chartSeries] != null));
  const timeLabel = (value: number) => new Date(value).toLocaleString(undefined, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });

  return (
    <section aria-label={t(($) => $.host.history)} className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-body font-medium">{t(($) => $.host.title)}</h2>
        <div className="flex gap-1">
          {(["1h", "24h", "7d"] as const).map((option) => (
            <Button key={option} variant={range === option ? "secondary" : "ghost"} size="sm" className="min-h-11 min-w-11" aria-pressed={range === option} onClick={() => setRange(option)}>{option}</Button>
          ))}
        </div>
      </div>
      {series.length ? (
        <ChartContainer config={chartSeries} className="h-52 w-full">
          <LineChart data={data} accessibilityLayer>
            <ChartLegend content={<ChartLegendContent className="flex-wrap" />} />
            <XAxis dataKey="timestamp" type="number" domain={["dataMin", "dataMax"]} tickFormatter={timeLabel} />
            <YAxis yAxisId="percent" domain={[0, 100]} tickFormatter={(v: number) => `${v}%`} width="auto" />
            {series.includes("GPU temperature") && <YAxis yAxisId="temperature" orientation="right" tickFormatter={(v: number) => `${v}°C`} width="auto" />}
            <ChartTooltip labelFormatter={(value) => typeof value === "number" ? timeLabel(value) : value} content={<ChartTooltipContent />} />
            {series.map((name) => (
              <Line key={name} dataKey={name} yAxisId={name === "GPU temperature" ? "temperature" : "percent"}
                stroke={chartSeries[name as keyof typeof chartSeries].color} dot={data.length === 1} strokeDasharray={name === "GPU temperature" ? "4 3" : undefined} isAnimationActive={false} />
            ))}
          </LineChart>
        </ChartContainer>
      ) : <p className="text-caption text-muted-foreground">{points ? t(($) => $.host.empty) : t(($) => $.host.loading)}</p>}
    </section>
  );
}
