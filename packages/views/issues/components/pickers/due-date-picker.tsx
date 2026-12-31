"use client";

import { CalendarDays } from "@multica/ui/icons";
import { dueDateHasTime, formatIssueDueDate, isIssueDueDatePast, toDateOnly } from "@multica/core/issues/date";
import type { UpdateIssueRequest } from "@multica/core/types";
import { DateOnlyPicker } from "../../../common/date-only-picker";
import { useLocale, useT } from "../../../i18n";

export function DueDatePicker({
  dueDate,
  onUpdate,
  trigger,
  triggerRender,
  tooltip,
  open,
  onOpenChange,
  align = "start",
  defaultOpen = false,
}: {
  dueDate: string | null;
  onUpdate: (updates: Partial<UpdateIssueRequest>) => void;
  trigger?: React.ReactNode;
  triggerRender?: React.ReactElement<Record<string, unknown>>;
  /** Hover tooltip naming the property; hidden while the picker is open. */
  tooltip?: React.ReactNode;
  open?: boolean;
  onOpenChange?: (v: boolean) => void;
  align?: "start" | "center" | "end";
  /** Open the popover on first mount. Used by progressive-disclosure
   *  sidebars so a newly-added field immediately enters edit state. */
  defaultOpen?: boolean;
}) {
  const { t } = useT("issues");
  const locale = useLocale();
  const timed = dueDate && dueDateHasTime(dueDate) ? new Date(dueDate) : null;
  const icon = <CalendarDays className="h-3.5 w-3.5 text-muted-foreground" />;
  return (
    <DateOnlyPicker
      value={timed ? toDateOnly(timed) : dueDate}
      onChange={(v) => onUpdate({ due_date: v })}
      icon={icon}
      placeholder={t(($) => $.pickers.due_date.trigger_label)}
      emptyLabel={t(($) => $.pickers.due_date.none)}
      highlightOverdue
      trigger={trigger ?? (timed && !triggerRender ? (
        <>
          {icon}
          <span className={isIssueDueDatePast(dueDate) ? "text-destructive" : undefined}>
            {formatIssueDueDate(dueDate, locale)}
          </span>
        </>
      ) : undefined)}
      triggerRender={triggerRender}
      tooltip={tooltip}
      open={open}
      onOpenChange={onOpenChange}
      align={align}
      defaultOpen={defaultOpen}
    />
  );
}
