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

export type GitHubFeedback = { kind: keyof typeof KIND_CLASS; login: string; url: string; repo: string; number: string };

/** Reads the server label "<kind> <login> <item URL>" of a comment mirrored from a linked PR. */
export function githubFeedbackOf(entry: Pick<TimelineEntry, "actor_source" | "actor_source_label">): GitHubFeedback | null {
  const [kind = "", login = "", url = "", ...rest] = entry.actor_source === "github" ? (entry.actor_source_label ?? "").split(" ") : [];
  const match = /^https:\/\/[^/\s]+\/[^/\s]+\/([^/\s]+)\/pull\/(\d+)#\S+$/.exec(url);
  if (rest.length > 0 || !login || !match || !Object.hasOwn(KIND_CLASS, kind)) return null;
  return { kind: kind as GitHubFeedback["kind"], login, url, repo: match[1] ?? "", number: match[2] ?? "" };
}

/** "@login" for a mirrored author with no verified member in this workspace, else null. */
export function externalGitHubName(entry: Pick<TimelineEntry, "actor_type" | "actor_source" | "actor_source_label">): string | null {
  const login = entry.actor_type === "system" ? githubFeedbackOf(entry)?.login : undefined;
  return login ? `@${login}` : null;
}

export function GitHubFeedbackLine({ feedback, className }: { feedback: GitHubFeedback; className?: string }) {
  const { t } = useT("issues");
  return (
    <div data-slot="comment-github-feedback" className={cn("flex min-w-0 flex-wrap items-center gap-2 pb-1", className)}>
      <span className={cn("inline-flex shrink-0 items-center gap-1.5 rounded-sm px-1.5 py-0.5 text-caption font-medium", KIND_CLASS[feedback.kind])}>
        <span aria-hidden className="size-1.5 rounded-full bg-current" />
        {t(($) => $.comment.github_source[feedback.kind])}
      </span>
      <a href={feedback.url} target="_blank" rel="noreferrer noopener" className="min-w-0 truncate text-label text-muted-foreground hover:text-foreground hover:underline">
        {`GitHub · ${feedback.repo} #${feedback.number}`}
      </a>
    </div>
  );
}
