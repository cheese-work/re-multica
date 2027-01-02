import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Area, AreaChart, CartesianGrid, XAxis, YAxis } from "recharts";
import { api } from "@multica/core/api";
import { useAuthStore } from "@multica/core/auth";
import { Button } from "@multica/ui/components/ui/button";
import { ChartContainer, ChartTooltip, ChartTooltipContent } from "@multica/ui/components/ui/chart";
import { useLocale, useT, useTimeAgo } from "../../i18n";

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

const gib = (bytes: number, locale: string) => (bytes / 2 ** 30).toLocaleString(locale, { maximumFractionDigits: 1 });
export function HostReadings({ sample, online, now }: { sample?: Point; online: boolean; now: number }) {
  const timeAgo = useTimeAgo();
  const { t } = useT("runtimes");
  const locale = useLocale();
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
            {value !== null && used !== undefined && total !== undefined && <div>{t(($) => $.host.capacity, { used: gib(used, locale), total: gib(total, locale) })}</div>}
            {temperature !== undefined && <div>{t(($) => $.host.temperature, { value: temperature })}</div>}
          </div>
        ))}
      </div>
    </div>
  );
}

const metrics = ["CPU", "RAM", "Disk", "GPU", "VRAM", "GPU °C"] as const;

export function HostHistory({ workspace, machine }: { workspace: string; machine: string }) {
  const { t } = useT("runtimes");
  const locale = useLocale();
  const [range, setRange] = useState<Range>("1h");
  const [metric, setMetric] = useState<(typeof metrics)[number]>("CPU");
  const points = useHostMetrics(workspace, true, machine, range);
  const samples = (points ?? []).map(({ at, gauges }) => {
    const usage = readings(gauges).map(({ value }) => value);
    const vram = percent(gauges.host_gpu_memory_used_bytes, gauges.host_gpu_memory_total_bytes);
    return { timestamp: Date.parse(at), values: [...usage, vram, gauges.host_gpu_temperature_celsius] };
  });
  const available = metrics.filter((_, index) => samples.some(({ values }) => values[index] != null));
  const selected = available.includes(metric) ? metric : available[0];
  const index = selected ? metrics.indexOf(selected) : -1;
  const data = samples.flatMap(({ timestamp, values }, i) => {
    const gap = timestamp - (samples[i - 1]?.timestamp ?? timestamp) > (range === "1h" ? 2 : 20) * 60_000;
    const point = { timestamp, value: values[index] ?? null };
    return gap ? [{ timestamp: timestamp - 1, value: null }, point] : [point];
  });
  const thermal = selected === "GPU °C";
  const withUnit = (value: number) => `${Math.round(value)}${thermal ? "°C" : "%"}`;
  const tickLabel = (value: number) => range === "7d"
    ? new Date(value).toLocaleDateString(locale, { month: "short", day: "numeric" })
    : new Date(value).toLocaleTimeString(locale, { hour: "numeric", minute: "2-digit" });

  return (
    <section aria-label={t(($) => $.host.history)} className="space-y-3">
      <div className="flex items-center gap-1">
        <h2 className="flex-1 pr-2 text-body font-medium">{t(($) => $.host.title)}</h2>
        {(["1h", "24h", "7d"] as const).map((option) => (
          <Button key={option} variant={range === option ? "secondary" : "ghost"} size="sm" className="min-h-11 min-w-11" aria-pressed={range === option} onClick={() => setRange(option)}>{option}</Button>
        ))}
      </div>
      {selected ? (
        <div className="min-w-0 rounded-lg border">
          <div className="grid grid-cols-3 gap-x-1 border-b px-2 py-1 sm:flex sm:flex-wrap">
            {available.map((name) => (
              <Button key={name} variant={selected === name ? "secondary" : "ghost"} size="sm" className="min-h-11 min-w-11" aria-pressed={selected === name} onClick={() => setMetric(name)}>{name}</Button>
            ))}
          </div>
          <ChartContainer config={{ value: { label: selected, color: thermal ? "var(--destructive)" : "var(--chart-1)" } }} className="h-56 w-full px-2 py-3 sm:h-64 sm:px-4">
            <AreaChart data={data} accessibilityLayer margin={{ left: 0, right: 12, top: 6, bottom: 0 }}>
              <CartesianGrid vertical={false} />
              <XAxis dataKey="timestamp" type="number" domain={["dataMin", "dataMax"]} tickFormatter={tickLabel} tick={{ fill: "var(--muted-foreground)" }} minTickGap={26} axisLine={false} tickLine={false} tickMargin={10} />
              <YAxis domain={[0, thermal ? "auto" : 100]} tickFormatter={withUnit} tick={{ fill: "var(--muted-foreground)" }} tickCount={5} width={45} axisLine={false} tickLine={false} />
              <ChartTooltip content={({ active, payload, label }) => <ChartTooltipContent active={active} payload={payload} labelFormatter={() => new Date(Number(label)).toLocaleString(locale)} formatter={(value) => <span className="font-medium tabular-nums">{selected} · {withUnit(Number(value))}</span>} />} />
              <Area dataKey="value" name={selected} stroke="var(--color-value)" strokeWidth={2} fill="var(--color-value)" fillOpacity={0.13} dot={data.filter(({ value }) => value !== null).length === 1} isAnimationActive={false} />
            </AreaChart>
          </ChartContainer>
        </div>
      ) : <p className="text-caption text-muted-foreground">{points ? t(($) => $.host.empty) : t(($) => $.host.loading)}</p>}
    </section>
  );
}
