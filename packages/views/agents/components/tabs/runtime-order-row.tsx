"use client";

import { useSortable } from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import type { RuntimeOrderEntry } from "@multica/core/agents/runtime-order";
import { GripVertical, Settings2, Trash2 } from "@multica/ui/icons";
import { IconButton } from "@multica/ui/components/common/icon-button";
import { Badge } from "@multica/ui/components/ui/badge";
import { useT } from "../../../i18n";

export function RuntimeOrderRow({
  entry,
  position,
  label,
  title,
  detail,
  current,
  lockedReason,
  disabled,
  onEdit,
  onRemove,
}: {
  entry: RuntimeOrderEntry;
  position: number;
  /** Tool and machine together, for button names. */
  label: string;
  title: string;
  detail: string | null;
  current: boolean;
  lockedReason: string | null;
  disabled: boolean;
  onEdit: () => void;
  onRemove: () => void;
}) {
  const { t } = useT("agents");
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } = useSortable({
    id: entry.runtime_id,
    disabled,
  });
  return (
    <div
      ref={setNodeRef}
      style={{ transform: CSS.Transform.toString(transform), transition }}
      className={`relative flex min-h-12 items-center gap-2 bg-card py-2 pl-2 pr-4 motion-reduce:transition-none! ${isDragging ? "z-10 shadow-surface" : ""}`}
    >
      <button
        type="button"
        disabled={disabled}
        aria-label={t(($) => $.runtime_order.drag, { name: label })}
        className="flex size-6 shrink-0 touch-none items-center justify-center rounded-md cursor-grab text-muted-foreground focus-visible:outline-2 focus-visible:outline-ring active:cursor-grabbing [@media(pointer:coarse)]:size-11"
        {...attributes}
        {...listeners}
        onKeyDown={(event) => {
          listeners?.onKeyDown?.(event);
          // The settings dialog stops arrow keys before they reach the
          // document, where dnd-kit listens during a keyboard drag.
          if (isDragging && (event.code === "ArrowUp" || event.code === "ArrowDown")) {
            event.preventDefault();
            document.dispatchEvent(new KeyboardEvent("keydown", { key: event.key, code: event.code }));
          }
        }}
      >
        <GripVertical className="size-4" />
      </button>
      <span className="w-4 shrink-0 text-caption text-muted-foreground tabular-nums">{position}</span>
      <div className="min-w-0 flex-1">
        <p className="truncate text-body">{title}</p>
        <p className="text-caption text-muted-foreground">
          {[detail, entry.model, lockedReason].filter(Boolean).join(" · ")}
        </p>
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
      <IconButton
        label={t(($) => $.runtime_order.settings_open, { name: label })}
        size="icon-sm"
        disabled={disabled}
        onClick={onEdit}
      >
        <Settings2 />
      </IconButton>
      <IconButton
        label={t(($) => $.runtime_order.remove, { name: label })}
        size="icon-sm"
        disabled={disabled || lockedReason !== null}
        onClick={onRemove}
      >
        <Trash2 />
      </IconButton>
    </div>
  );
}
