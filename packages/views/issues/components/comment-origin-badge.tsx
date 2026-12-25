"use client";

import { AppWindow, KeyRound } from "@multica/ui/icons";
import type { TimelineEntry } from "@multica/core/types";
import { Tooltip, TooltipContent, TooltipTrigger } from "@multica/ui/components/ui/tooltip";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";

type CommentOriginBadgeProps = {
  entry: Pick<TimelineEntry, "actor_source">;
  className?: string;
};

/**
 * Says whether a person's comment was written in a signed-in app or with a
 * personal access token (CLI, API). The server records it from the credential.
 * Renders nothing when it is unknown; MCP has its own badge.
 */
export function CommentOriginBadge({ entry, className }: CommentOriginBadgeProps) {
  const { t } = useT("issues");
  const source = entry.actor_source;
  if (source !== "session" && source !== "token") return null;

  const Icon = source === "session" ? AppWindow : KeyRound;
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <span
            data-slot="comment-origin-badge"
            className={cn(
              "inline-flex shrink-0 cursor-default items-center gap-1 rounded-sm border border-border bg-muted px-1.5 py-0.5 text-micro font-medium text-muted-foreground",
              className,
            )}
          >
            <Icon className="size-3 shrink-0" aria-hidden="true" />
            {t(($) => $.comment.origin[source])}
          </span>
        }
      />
      <TooltipContent side="top" className="max-w-72">
        {t(($) => $.comment.origin[`${source}_hint`])}
      </TooltipContent>
    </Tooltip>
  );
}
