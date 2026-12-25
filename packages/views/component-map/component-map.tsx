"use client";

// A parsed component map you can walk: drawing or list, a panel for one box,
// find by name, and keys that work only while the map has focus.
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import type { ComponentMapData } from "@multica/core/docs/component-map";
import { isImeComposing } from "@multica/core/utils";
import { TriangleAlert } from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { Skeleton } from "@multica/ui/components/ui/skeleton";
import { cn } from "@multica/ui/lib/utils";
import { useZoomCanvas } from "../editor/hooks/use-zoom-canvas";
import { ZoomCanvas, ZoomControls } from "../editor/zoom-canvas";
import { useT } from "../i18n";
import { layoutGraph, layoutRows, neighbourInDirection, uniqueComponents, type ArrowKey, type Drawing } from "./layout";
import { MapBoxes, MapList } from "./map-boxes";
import { LiveFilters, LiveNotice, type LiveFilter } from "./live-bar";
import { MapPanel } from "./map-panel";
import { useLiveMap } from "./use-live-map";

const ARROWS = new Set(["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"]);

/** `rows` is computed at once; `TB` and `LR` wait for dagre. */
function useDrawing(map: ComponentMapData): Drawing | null {
  const rows = useMemo(() => (map.layout === "rows" ? layoutRows(map) : null), [map]);
  const [graph, setGraph] = useState<Drawing | null>(null);
  useEffect(() => {
    if (map.layout === "rows") return;
    let stale = false;
    // A chunk that fails to load leaves the list, which needs no layout.
    void layoutGraph(map).then(
      (drawing) => !stale && setGraph(drawing),
      () => {},
    );
    return () => {
      stale = true;
    };
  }, [map]);
  return rows ?? graph;
}

export function ComponentMap({ map, onEdit }: { map: ComponentMapData; onEdit: (line: number) => void }) {
  const { t } = useT("docs");
  const components = useMemo(() => uniqueComponents(map), [map]);
  const drawing = useDrawing(map);
  const canvas = useZoomCanvas({ content: drawing });
  const [selected, setSelected] = useState<string | null>(null);
  const [showDrawing, setShowDrawing] = useState(false);
  const [filter, setFilter] = useState<LiveFilter | null>(null);
  const live = useLiveMap(components);
  /** The text in the find box, or null while it is closed. */
  const [query, setQuery] = useState<string | null>(null);
  const rootRef = useRef<HTMLDivElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);
  const backRef = useRef<HTMLButtonElement>(null);
  const component = components.find((c) => c.id === selected);

  const matches = query?.trim()
    ? components.filter((c) => c.name.toLowerCase().includes(query.trim().toLowerCase()))
    : null;
  const lit = useMemo(() => {
    if (matches) return new Set(matches.map((c) => c.id));
    if (filter) {
      const ids = components.filter((c) => live.states.get(c.id)?.kind === filter).map((c) => c.id);
      return new Set(selected ? [selected, ...ids] : ids);
    }
    if (!selected) return null;
    const near = map.edges.flatMap((e) => (e.from === selected ? [e.to] : e.to === selected ? [e.from] : []));
    return new Set([selected, ...near]);
  }, [matches, filter, live.states, components, selected, map]);

  const focusBox = (id: string) => {
    const nodes = [...(rootRef.current?.querySelectorAll<HTMLElement>(`[data-map-id="${id}"]`) ?? [])];
    // The list and the drawing both hold the box; CSS hides one of them.
    const node = nodes.find((n) => n.offsetParent) ?? nodes.at(-1);
    node?.focus({ preventScroll: true });
    const view = node?.closest(".zoom-canvas")?.getBoundingClientRect();
    const box = node?.getBoundingClientRect();
    if (view && box && (box.left < view.left || box.right > view.right || box.top < view.top || box.bottom > view.bottom)) {
      canvas.fit();
    }
  };

  const close = () => {
    const last = selected;
    setSelected(null);
    // After the list is back on a narrow screen.
    if (last) requestAnimationFrame(() => focusBox(last));
  };

  // On a narrow screen the panel replaces the list, so focus moves with it.
  useLayoutEffect(() => {
    if (selected && backRef.current?.offsetParent) backRef.current.focus();
  }, [selected]);

  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.metaKey || event.ctrlKey || event.altKey || isImeComposing(event)) return;
    const target = event.target as HTMLElement;
    const stop = () => {
      event.preventDefault();
      event.stopPropagation();
    };
    if (event.key === "Escape") {
      if (query !== null) {
        stop();
        setQuery(null);
        rootRef.current?.focus();
      } else if (selected) {
        stop();
        close();
      }
      return;
    }
    if (target instanceof HTMLInputElement) return;
    if (event.key === "/") {
      stop();
      setQuery("");
      return;
    }
    const id = target.closest<HTMLElement>("[data-map-id]")?.dataset.mapId;
    // Enter opens the component (a click on the box), then its first link.
    if (event.key === "Enter" && id && id === selected) {
      stop();
      panelRef.current?.querySelector<HTMLElement>("a[href]")?.click();
      return;
    }
    const onMap = id || target === rootRef.current || target.classList.contains("zoom-canvas");
    if (!ARROWS.has(event.key) || !onMap) return;
    // The canvas would pan on the same key.
    stop();
    const next = id
      ? drawing && neighbourInDirection(drawing, id, event.key as ArrowKey)
      : (selected ?? components[0]?.id);
    if (!next) return;
    if (selected) setSelected(next);
    focusBox(next);
  };

  const error = map.errors[0]?.match(/^[^:]*:(\d+): (.*)$/);
  const duplicate = map.components.find((c, i) => map.components.findIndex((o) => o.id === c.id) !== i);
  const problem = error
    ? { line: Number(error[1]), message: error[2]! }
    : duplicate && { line: duplicate.line, message: t(($) => $.map.duplicate_id, { id: duplicate.id }) };
  const view = { components, selected, lit, states: live.states, onSelect: setSelected };

  return (
    <div
      ref={rootRef}
      role="region"
      aria-label={t(($) => $.map.label)}
      tabIndex={-1}
      onKeyDownCapture={onKeyDown}
      // Focusing a box outside the view would scroll the canvas under its transform.
      onScrollCapture={(e) => {
        const el = e.target as HTMLElement;
        if (el.classList.contains("zoom-canvas")) el.scrollLeft = el.scrollTop = 0;
      }}
      className="@container flex min-h-[32rem] flex-1 flex-col border-t outline-none"
    >
      {problem && (
        <div role="alert" className="flex flex-wrap items-center gap-2 border-b bg-warning/10 px-4 py-2 text-body">
          <TriangleAlert className="size-4 shrink-0" />
          <span className="font-medium">{t(($) => $.map.error)}</span>
          <span className="min-w-0 flex-1 wrap-anywhere">{t(($) => $.map.error_line, problem)}</span>
          <Button size="sm" variant="outline" onClick={() => onEdit(problem.line)}>
            {t(($) => $.map.open_line, { line: problem.line })}
          </Button>
        </div>
      )}
      <LiveNotice live={live} />
      <div className="flex flex-1 flex-col @4xl:min-h-0 @4xl:flex-row">
        <div className={cn("flex min-w-0 flex-1 flex-col @[40rem]:flex-none @4xl:flex-1", component && "hidden @[40rem]:flex")}>
          <div className="flex flex-wrap items-center gap-2 px-4 py-2">
            {query === null ? (
              <Button size="sm" variant="ghost" onClick={() => setQuery("")}>
                {t(($) => $.map.find)}
              </Button>
            ) : (
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  const first = matches?.[0];
                  if (!first) return;
                  setQuery(null);
                  setSelected(first.id);
                  focusBox(first.id);
                }}
              >
                <Input
                  autoFocus
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  aria-label={t(($) => $.map.find)}
                  placeholder={t(($) => $.map.find_placeholder)}
                  className="h-7 w-56"
                />
              </form>
            )}
            <LiveFilters live={live} filter={filter} onChange={setFilter} />
            <div className="flex-1" />
            <Button size="sm" variant="outline" className="@[40rem]:hidden" onClick={() => setShowDrawing((v) => !v)}>
              {showDrawing ? t(($) => $.map.show_list) : t(($) => $.map.show_drawing)}
            </Button>
            <ZoomControls canvas={canvas} className={cn(!showDrawing && "hidden @[40rem]:flex")} />
          </div>
          <div className={cn("@[40rem]:hidden", showDrawing && "hidden")}>
            <MapList {...view} />
          </div>
          <div className={cn("min-h-96 flex-1 flex-col", showDrawing ? "flex" : "hidden @[40rem]:flex")}>
            {drawing ? (
              <ZoomCanvas canvas={canvas} content={drawing} label={t(($) => $.map.label)}>
                <MapBoxes drawing={drawing} {...view} />
              </ZoomCanvas>
            ) : (
              <div role="status" aria-label={t(($) => $.map.loading)} className="flex flex-wrap gap-6 p-6">
                {components.map((c) => (
                  <Skeleton key={c.id} className="h-21 w-50" />
                ))}
              </div>
            )}
          </div>
        </div>
        {/* Below the drawing, then beside it: it never covers a box, and opening one moves none. */}
        <aside
          ref={panelRef}
          className={cn(
            component ? "w-full" : "hidden",
            "min-w-0 @[40rem]:block @[40rem]:border-t @4xl:w-72 @4xl:shrink-0 @4xl:overflow-y-auto @4xl:border-t-0 @4xl:border-l",
          )}
        >
          {component ? (
            <MapPanel
              key={component.id}
              map={map}
              component={component}
              components={components}
              backRef={backRef}
              onSelect={setSelected}
              onClose={close}
              onEdit={onEdit}
            />
          ) : (
            <p className="p-4 text-body text-muted-foreground">{t(($) => $.map.hint)}</p>
          )}
        </aside>
      </div>
    </div>
  );
}
