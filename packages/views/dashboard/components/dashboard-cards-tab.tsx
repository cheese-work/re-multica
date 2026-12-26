"use client";

import { useQuery } from "@tanstack/react-query";
import { Bar, BarChart, CartesianGrid, Line, LineChart, XAxis, YAxis } from "recharts";
import type { DashboardPage } from "@multica/core/api/schemas";
import { useAuthStore } from "@multica/core/auth";
import { dashboardPageOptions } from "@multica/core/dashboard";
import { useWorkspaceId } from "@multica/core/hooks";
import { pinListOptions, useCreatePin, useDeletePin } from "@multica/core/pins";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import {
  ChartContainer,
  ChartLegend,
  ChartLegendContent,
  ChartTooltip,
  ChartTooltipContent,
} from "@multica/ui/components/ui/chart";
import { Skeleton } from "@multica/ui/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@multica/ui/components/ui/table";
import { useT, useTimeAgo } from "../../i18n";

type Point = DashboardPage["queries"][string]["points"][number];
type Surface = NonNullable<DashboardPage["surface"]>;
type Card = Surface["createSurface"]["components"][number];

const KNOWN = new Set(["Number", "Line", "Bar", "Table", "Status"]);

/** The unit follows the query name; the server's query list is closed. */
function formatValue(query: string, value: number): string {
  const n = value.toLocaleString(undefined, { maximumFractionDigits: 2 });
  if (query.includes("pct") || query.includes("quota_used")) return `${n}%`;
  if (query.includes("usd")) return `$${n}`;
  if (query.includes("pace")) return `${n}×`;
  if (query.includes("hours")) return `${n}h`;
  return n;
}

/** The newest point of each series, even when its value is null. */
function latestBySeries(points: Point[]): Point[] {
  const latest = new Map<string, Point>();
  for (const point of points) {
    const seen = latest.get(point.series);
    if (!seen || point.at >= seen.at) latest.set(point.series, point);
  }
  return [...latest.values()].sort((a, b) => a.series.localeCompare(b.series));
}

function useSeriesLabel(query: string) {
  const { t } = useT("usage");
  return (series: string) =>
    query.startsWith("sub2api.") ? t(($) => $.cards.account, { id: series }) : series;
}

function Age({ point }: { point: Point }) {
  const timeAgo = useTimeAgo();
  return (
    <span className="text-caption text-muted-foreground">
      {point.updated_at ? timeAgo(point.updated_at) : point.at}
    </span>
  );
}

function Value({ query, value }: { query: string; value: number | null }) {
  const { t } = useT("usage");
  if (value === null) {
    return <span className="text-muted-foreground">{t(($) => $.cards.no_data)}</span>;
  }
  return <span className="tabular-nums">{formatValue(query, value)}</span>;
}

function SeriesList({ card, points }: { card: Card; points: Point[] }) {
  const { t } = useT("usage");
  const label = useSeriesLabel(card.query);
  return (
    <ul className="space-y-2">
      {latestBySeries(points).map((point) => (
        <li key={point.series} className="flex items-baseline gap-2">
          <span className="min-w-0 flex-1 truncate text-muted-foreground">{label(point.series)}</span>
          {card.component === "Status" && point.value !== null ? (
            card.query.includes("pace") ? (
              <Badge variant={point.value > 1 ? "destructive" : "secondary"}>
                {point.value > 1 ? t(($) => $.cards.over_pace) : t(($) => $.cards.on_pace)}
              </Badge>
            ) : (
              <Badge variant="secondary">{t(($) => $.cards.reported)}</Badge>
            )
          ) : null}
          <span className={card.component === "Number" ? "text-title font-semibold" : undefined}>
            <Value query={card.query} value={point.value} />
          </span>
          <Age point={point} />
        </li>
      ))}
    </ul>
  );
}

function PointsTable({ card, points }: { card: Card; points: Point[] }) {
  const { t } = useT("usage");
  const label = useSeriesLabel(card.query);
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>{t(($) => $.cards.series)}</TableHead>
          <TableHead>{t(($) => $.cards.value)}</TableHead>
          <TableHead>{t(($) => $.cards.age)}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {latestBySeries(points).map((point) => (
          <TableRow key={point.series}>
            <TableCell>{label(point.series)}</TableCell>
            <TableCell>
              <Value query={card.query} value={point.value} />
            </TableCell>
            <TableCell>
              <Age point={point} />
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

function TrendChart({ card, points }: { card: Card; points: Point[] }) {
  const label = useSeriesLabel(card.query);
  const series = latestBySeries(points);
  // Series names come from data, so rows are keyed by position, not by name.
  const keys = series.map((_, index) => `s${index}`);
  const rows = new Map<string, Record<string, string | number | null>>();
  for (const point of points) {
    const row = rows.get(point.at) ?? { at: point.at, day: point.at.slice(5) };
    row[`s${series.findIndex((s) => s.series === point.series)}`] = point.value;
    rows.set(point.at, row);
  }
  const data = [...rows.values()].sort((a, b) => String(a.at).localeCompare(String(b.at)));
  const config = Object.fromEntries(
    series.map((s, index) => [
      `s${index}`,
      { label: label(s.series), color: `var(--chart-${(index % 5) + 1})` },
    ]),
  );
  const Chart = card.component === "Line" ? LineChart : BarChart;
  return (
    <>
      <ChartContainer config={config} className="aspect-[2/1] w-full">
        <Chart data={data} margin={{ left: 0, right: 8, top: 4, bottom: 0 }}>
          <CartesianGrid vertical={false} />
          <XAxis dataKey="day" tickLine={false} axisLine={false} tickMargin={8} />
          <YAxis tickLine={false} axisLine={false} width="auto" />
          <ChartTooltip content={<ChartTooltipContent />} />
          <ChartLegend content={<ChartLegendContent />} />
          {keys.map((key) =>
            card.component === "Line" ? (
              <Line key={key} dataKey={key} stroke={`var(--color-${key})`} isAnimationActive={false} />
            ) : (
              <Bar key={key} dataKey={key} fill={`var(--color-${key})`} isAnimationActive={false} />
            ),
          )}
        </Chart>
      </ChartContainer>
      {/* The chart shows the trend; this row gives each latest value and its age. */}
      <SeriesList card={card} points={points} />
    </>
  );
}

function CardBody({ card, result }: { card: Card; result: DashboardPage["queries"][string] | undefined }) {
  const { t } = useT("usage");
  const note = (text: string) => <p className="text-muted-foreground">{text}</p>;
  if (!KNOWN.has(card.component)) return note(t(($) => $.cards.unsupported));
  switch (result?.status) {
    case "ok":
      break;
    case "not_connected":
      return note(t(($) => $.cards.not_connected));
    case "no_access":
      return note(t(($) => $.cards.no_access));
    case "unknown_query":
      return note(t(($) => $.cards.unknown_query));
    default:
      return note(t(($) => $.cards.no_data));
  }
  const points = result.points;
  if (points.length === 0) return note(t(($) => $.cards.no_data));
  if (card.component === "Table") return <PointsTable card={card} points={points} />;
  if (card.component === "Line" || card.component === "Bar") {
    return <TrendChart card={card} points={points} />;
  }
  return <SeriesList card={card} points={points} />;
}

function PinPageButton({ wsId }: { wsId: string }) {
  const { t } = useT("usage");
  const userId = useAuthStore((s) => s.user?.id ?? "");
  const { data: pins = [] } = useQuery({ ...pinListOptions(wsId, userId), enabled: !!userId });
  const createPin = useCreatePin();
  const deletePin = useDeletePin();
  const pinned = pins.some((pin) => pin.item_type === "dashboard" && pin.item_id === wsId);
  return (
    <Button
      variant="outline"
      size="sm"
      disabled={createPin.isPending || deletePin.isPending}
      onClick={() =>
        pinned
          ? deletePin.mutate({ itemType: "dashboard", itemId: wsId })
          : createPin.mutate({ item_type: "dashboard", item_id: wsId })
      }
    >
      {pinned ? t(($) => $.cards.unpin) : t(($) => $.cards.pin)}
    </Button>
  );
}

/** The workspace page of agent-written cards. */
export function DashboardCardsTab() {
  const { t } = useT("usage");
  const wsId = useWorkspaceId();
  const { data: page, isPending } = useQuery(dashboardPageOptions(wsId));
  if (isPending) return <Skeleton className="h-40 w-full" />;
  if (!page) return <p className="text-muted-foreground">{t(($) => $.cards.load_failed)}</p>;

  const all = page.surface?.createSurface.components ?? [];
  const order = all.find((c) => c.id === "root")?.children ?? [];
  const cards = order.length
    ? order.flatMap((id) => all.find((c) => c.id === id) ?? [])
    : all.filter((c) => c.id !== "root");

  return (
    <div className="space-y-4">
      <div className="flex justify-end">
        <PinPageButton wsId={wsId} />
      </div>
      {cards.length === 0 ? (
        <div className="space-y-1 text-center">
          <p className="font-medium">{t(($) => $.cards.empty_title)}</p>
          <p className="text-muted-foreground">{t(($) => $.cards.empty_hint)}</p>
        </div>
      ) : (
        <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
          {cards.map((card) => (
            <section
              key={card.id}
              aria-label={card.title || card.query}
              className="min-w-0 space-y-3 rounded-lg border bg-card p-4"
            >
              <h2 className="text-body font-medium">{card.title || card.query}</h2>
              <CardBody card={card} result={page.queries[card.query]} />
            </section>
          ))}
        </div>
      )}
    </div>
  );
}
