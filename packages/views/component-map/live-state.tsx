"use client";

// The words and marks of one live state. Colour marks attention only, and each
// state has words or a shape besides it.
import type { LiveState } from "@multica/core/docs/component-map-live";
import { useT } from "../i18n";

export function useLiveLabel() {
  const { t } = useT("docs");
  return (state: LiveState): string => {
    switch (state.kind) {
      case "you":
        return t(($) => $.map.live.you);
      case "moving":
        return t(($) => $.map.live.moving, { identifier: state.identifier });
      case "quiet":
        return t(($) => $.map.live.open_issues, { count: state.open });
      case "stuck":
        if (state.reason === "checks_failed") return t(($) => $.map.live.checks_failed, { number: state.number });
        if (state.reason === "review_stale") return t(($) => $.map.live.review_stale, { count: state.days });
        return t(($) => $.map.live[state.reason as "blocked" | "run_failed"]);
    }
  };
}

export function StuckMark() {
  return (
    <svg aria-hidden viewBox="0 0 12 12" className="size-3 shrink-0 fill-warning">
      <path d="M3 2h2v8H3zM7 2h2v8H7z" />
    </svg>
  );
}

export function MovingMark() {
  return <span aria-hidden className="size-1.5 shrink-0 rounded-full bg-brand" />;
}

export function LiveLine({ state }: { state: LiveState }) {
  const label = useLiveLabel()(state);
  if (state.kind === "you") {
    return <span className="w-fit max-w-full truncate rounded-md bg-brand px-1.5 text-caption font-medium text-brand-foreground">{label}</span>;
  }
  return (
    <span className="flex min-w-0 items-center gap-1.5 text-caption text-muted-foreground">
      {state.kind === "stuck" && <StuckMark />}
      {state.kind === "moving" && <MovingMark />}
      <span className={state.kind === "stuck" ? "truncate font-medium text-warning" : "truncate"}>{label}</span>
    </span>
  );
}
