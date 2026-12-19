"use client";

import type { TimelineEntry } from "@multica/core/types";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";

const KIND_CLASS = {
  approved: "bg-success/10 text-success",
  changes_requested: "bg-destructive/10 text-destructive",
  review_comment: "bg-warning/10 text-warning",
  pr_comment: "bg-muted text-muted-foreground",
} as const;

export type GitHubFeedback = {
  kind: keyof typeof KIND_CLASS;
  login: string;
  url: string;
  repo: string;
  number: string;
};

const ITEM_URL = /^https:\/\/[^/\s]+\/[^/\s]+\/([^/\s]+)\/pull\/(\d+)#\S+$/;

/**
 * Reads a comment mirrored from a linked GitHub PR. The server stamps
 * actor_source "github" and the label "<kind> <login> <item URL>"; anything
 * else renders as an ordinary comment.
 */
export function githubFeedbackOf(
  entry: Pick<TimelineEntry, "actor_source" | "actor_source_label">,
): GitHubFeedback | null {
  if (entry.actor_source !== "github") return null;
  const [kind, login, url, ...rest] = (entry.actor_source_label ?? "").split(" ");
  const match = url ? ITEM_URL.exec(url) : null;
  if (rest.length > 0 || !kind || !login || !url || !match || !Object.hasOwn(KIND_CLASS, kind)) return null;
  return { kind: kind as GitHubFeedback["kind"], login, url, repo: match[1] ?? "", number: match[2] ?? "" };
}

/** The GitHub login beside a linked member's name, or "External" in place of a member. */
export function GitHubFeedbackAuthor({ feedback, external }: { feedback: GitHubFeedback; external: boolean }) {
  const { t } = useT("issues");
  return (
    <span className="min-w-0 truncate text-label text-muted-foreground">
      {external ? t(($) => $.comment.github_source.external) : `@${feedback.login}`}
    </span>
  );
}

/** Kind badge and a link to the review or comment on GitHub. */
export function GitHubFeedbackLine({ feedback, className }: { feedback: GitHubFeedback; className?: string }) {
  const { t } = useT("issues");
  return (
    <div data-slot="comment-github-feedback" className={cn("flex min-w-0 flex-wrap items-center gap-2 pb-1", className)}>
      <span className={cn("inline-flex shrink-0 items-center gap-1.5 rounded-sm px-1.5 py-0.5 text-caption font-medium", KIND_CLASS[feedback.kind])}>
        <span aria-hidden className="size-1.5 rounded-full bg-current" />
        {t(($) => $.comment.github_source[feedback.kind])}
      </span>
      <a
        href={feedback.url}
        target="_blank"
        rel="noreferrer noopener"
        className="min-w-0 truncate text-label text-muted-foreground hover:text-foreground hover:underline"
      >
        {t(($) => $.comment.github_source.source, { repo: feedback.repo, number: feedback.number })}
      </a>
    </div>
  );
}
