"use client";

// The drawing and the list: the two ways to see the components of a map.
import { useId } from "react";
import type { ComponentStatus, MapComponent } from "@multica/core/docs/component-map";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../i18n";
import { BOX, type Drawing } from "./layout";

const DIM = "opacity-30";
const FADE = "transition-opacity duration-150 ease-ui-out motion-reduce:transition-none";

/** A status has a shape as well as a word; it never has a colour of its own. */
export function StatusShape({ status }: { status: ComponentStatus }) {
  return (
    <svg aria-hidden viewBox="0 0 12 12" className="size-3 shrink-0 text-muted-foreground">
      <circle
        cx="6"
        cy="6"
        r="4.5"
        fill={status === "done" ? "currentColor" : "none"}
        stroke="currentColor"
        strokeWidth="1.5"
        strokeDasharray={status === "unknown" ? "2 2" : undefined}
      />
      {status === "partial" && <path d="M6 1.5a4.5 4.5 0 0 0 0 9z" fill="currentColor" />}
    </svg>
  );
}

interface ViewProps {
  components: MapComponent[];
  selected: string | null;
  /** Ids to keep at full strength, or null for all. Filters dim; they never move a box. */
  lit: Set<string> | null;
  onSelect: (id: string) => void;
}

export function MapBoxes({ drawing, components, selected, lit, onSelect }: ViewProps & { drawing: Drawing }) {
  const { t } = useT("docs");
  const marker = useId().replace(/\W/g, "");
  return (
    <>
      <svg aria-hidden width={drawing.width} height={drawing.height} className="pointer-events-none absolute inset-0">
        <defs>
          {[["plain", "fill-muted-foreground"], ["near", "fill-brand"]].map(([kind, fill]) => (
            <marker key={kind} id={`${marker}-${kind}`} viewBox="0 0 8 8" refX="7" refY="4" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
              <path d="M0 0L8 4L0 8z" className={fill} />
            </marker>
          ))}
        </defs>
        {drawing.arrows.map((arrow, i) => {
          const near = arrow.from === selected || arrow.to === selected;
          const faded = lit && !(lit.has(arrow.from) && lit.has(arrow.to) && (!selected || near));
          const head = `url(#${marker}-${near ? "near" : "plain"})`;
          return (
            <g key={i} className={cn(FADE, faded && DIM)}>
              <path
                d={arrow.path}
                fill="none"
                strokeWidth="1.5"
                strokeDasharray={arrow.state === "works" ? undefined : "5 4"}
                markerEnd={head}
                markerStart={arrow.state === "conflict" ? head : undefined}
                className={near ? "stroke-brand" : "stroke-muted-foreground"}
              />
              <text
                x={arrow.labelX}
                y={arrow.labelY}
                textAnchor="middle"
                className={cn(
                  "stroke-background stroke-[4px] text-micro [paint-order:stroke]",
                  near ? "fill-foreground font-semibold" : "fill-muted-foreground",
                )}
              >
                {arrow.label}
              </text>
            </g>
          );
        })}
      </svg>
      <ul>
        {components.map((c) => {
          const at = drawing.boxes.get(c.id)!;
          return (
            <li key={c.id}>
              <button
                type="button"
                data-map-id={c.id}
                aria-pressed={c.id === selected}
                aria-label={`${c.name}. ${t(($) => $.map.status[c.status])}. ${c.problem}`}
                title={c.problem}
                style={{ left: at.x, top: at.y, width: BOX.width, height: BOX.height }}
                // The canvas captures the pointer to pan, which would take the click.
                onPointerDown={(e) => e.stopPropagation()}
                onDoubleClick={(e) => e.stopPropagation()}
                onClick={() => onSelect(c.id)}
                className={cn(
                  "absolute flex cursor-pointer flex-col gap-1 overflow-hidden rounded-lg border bg-card p-3 text-left hover:bg-accent",
                  "focus-visible:outline-2 focus-visible:outline-ring",
                  FADE,
                  c.id === selected && "border-brand ring-2 ring-brand/30",
                  lit && !lit.has(c.id) && DIM,
                )}
              >
                <span className="flex w-full items-center gap-1.5">
                  <StatusShape status={c.status} />
                  <span className="truncate text-body font-semibold text-foreground">{c.name}</span>
                </span>
                <span className="line-clamp-2 text-caption text-muted-foreground">{c.problem}</span>
              </button>
            </li>
          );
        })}
      </ul>
    </>
  );
}

export function MapList({ components, selected, lit, onSelect }: ViewProps) {
  const { t } = useT("docs");
  const groups = new Map<string, MapComponent[]>();
  for (const c of components) groups.set(c.group, [...(groups.get(c.group) ?? []), c]);
  return (
    <div className="space-y-4 px-4 py-3">
      {[...groups].map(([group, rows]) => (
        <section key={group} aria-label={group || undefined}>
          {group && <h3 className="mb-1 text-caption font-medium text-muted-foreground">{group}</h3>}
          <ul className="divide-y rounded-lg border">
            {rows.map((c) => (
              <li key={c.id}>
                <button
                  type="button"
                  data-map-id={c.id}
                  aria-pressed={c.id === selected}
                  onClick={() => onSelect(c.id)}
                  className={cn(
                    "flex min-h-11 w-full items-center gap-2 px-3 py-2 text-left text-body hover:bg-accent",
                    "focus-visible:outline-2 focus-visible:outline-ring",
                    FADE,
                    lit && !lit.has(c.id) && DIM,
                  )}
                >
                  <StatusShape status={c.status} />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate font-medium text-foreground">{c.name}</span>
                    <span className="block truncate text-caption text-muted-foreground">{c.problem}</span>
                  </span>
                  <span className="shrink-0 text-caption text-muted-foreground">{t(($) => $.map.status[c.status])}</span>
                </button>
              </li>
            ))}
          </ul>
        </section>
      ))}
    </div>
  );
}
