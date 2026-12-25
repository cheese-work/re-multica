"use client";

// The filters over the map, and the line that says the live data is old.
import type { LiveState } from "@multica/core/docs/component-map-live";
import { Button } from "@multica/ui/components/ui/button";
import { TriangleAlert } from "@multica/ui/icons";
import { useT, useTimeAgo } from "../i18n";
import { MovingMark, StuckMark } from "./live-state";
import type { LiveMap } from "./use-live-map";

export type LiveFilter = Exclude<LiveState["kind"], "quiet">;

const FILTERS: LiveFilter[] = ["you", "stuck", "moving"];

export function LiveFilters({
  live,
  filter,
  onChange,
}: {
  live: LiveMap;
  filter: LiveFilter | null;
  onChange: (filter: LiveFilter | null) => void;
}) {
  const { t } = useT("docs");
  if (live.readAt === null) return null;
  const counts = { you: 0, stuck: 0, moving: 0, quiet: 0 };
  for (const state of live.states.values()) counts[state.kind]++;
  return (
    <div role="group" aria-label={t(($) => $.map.live.filters)} className="flex flex-wrap items-center gap-1.5">
      {FILTERS.map((kind) => (
        <Button
          key={kind}
          size="sm"
          variant={kind === "you" && counts.you > 0 ? "brand" : "outline"}
          aria-pressed={filter === kind}
          disabled={counts[kind] === 0 && filter !== kind}
          onClick={() => onChange(filter === kind ? null : kind)}
          className="aria-pressed:ring-2 aria-pressed:ring-brand/40"
        >
          {kind === "stuck" && <StuckMark />}
          {kind === "moving" && <MovingMark />}
          {/* The space is for the accessible name; the button's gap draws it. */}
          <span className="font-semibold tabular-nums">{counts[kind]}</span>{" "}
          {t(($) => $.map.live.filter[kind], { count: counts[kind] })}
        </Button>
      ))}
    </div>
  );
}

export function LiveNotice({ live }: { live: LiveMap }) {
  const { t } = useT("docs");
  const timeAgo = useTimeAgo();
  if (!live.failure) return null;
  return (
    <div role="status" className="flex flex-wrap items-center gap-2 border-b bg-muted px-4 py-2 text-body">
      <TriangleAlert className="size-4 shrink-0" />
      <span className="min-w-0 flex-1">
        {live.failure === "partial" || live.readAt === null
          ? t(($) => $.map.live.unavailable)
          : t(($) => $.map.live.stale, { time: timeAgo(new Date(live.readAt).toISOString()) })}
      </span>
      <Button size="sm" variant="outline" onClick={live.retry}>
        {t(($) => $.map.live.retry)}
      </Button>
    </div>
  );
}
