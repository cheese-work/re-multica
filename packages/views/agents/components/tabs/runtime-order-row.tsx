"use client";

import type { RuntimeOrderEntry } from "@multica/core/agents/runtime-order";
import { Badge } from "@multica/ui/components/ui/badge";
import { useT } from "../../../i18n";

export function RuntimeOrderRow({
  entry,
  position,
  label,
  current,
}: {
  entry: RuntimeOrderEntry;
  position: number;
  label: string;
  current: boolean;
}) {
  const { t } = useT("agents");
  return (
    <div className="flex min-h-12 items-center gap-2 px-4 py-2">
      <span className="w-4 shrink-0 text-caption text-muted-foreground tabular-nums">{position}</span>
      <div className="min-w-0 flex-1">
        <p className="truncate text-body">{label}</p>
        {entry.model && <p className="text-caption text-muted-foreground">{entry.model}</p>}
      </div>
      {current && <Badge variant="secondary">{t(($) => $.runtime_order.in_use)}</Badge>}
      {/* A new entry has no state until it is saved. */}
      {entry.since && (
        <Badge variant={entry.blocked ? "destructive" : "outline"}>
          {entry.blocked
            ? t(($) => $.runtime_order.blocked[entry.blocked as "offline"], {
                defaultValue: t(($) => $.runtime_order.blocked_unknown),
              })
            : t(($) => $.runtime_order.ready)}
        </Badge>
      )}
    </div>
  );
}
