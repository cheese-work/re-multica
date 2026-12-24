"use client";

import type { ReactNode } from "react";
import { CircleHelp } from "@multica/ui/icons";
import { IconButton } from "@multica/ui/components/common/icon-button";
import {
  Popover,
  PopoverContent,
  PopoverTitle,
  PopoverTrigger,
} from "@multica/ui/components/ui/popover";

/**
 * A (?) button that opens a short explanation next to a label. A popover, not
 * a tooltip, so it opens by click, tap and keyboard. `label` names the button
 * for screen readers and titles the popup.
 */
export function HelpPopover({ label, children }: { label: string; children: ReactNode }) {
  return (
    <Popover>
      <PopoverTrigger
        render={
          <IconButton label={label} size="icon-xs" className="text-muted-foreground">
            <CircleHelp />
          </IconButton>
        }
      />
      <PopoverContent align="start" className="w-80 max-w-[calc(100vw-2rem)] space-y-2 text-caption">
        <PopoverTitle className="text-body font-medium">{label}</PopoverTitle>
        {children}
      </PopoverContent>
    </Popover>
  );
}
