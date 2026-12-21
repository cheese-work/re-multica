"use client";
import type { TimelineEntry } from "@multica/core/types";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";
import { GitHubMark } from "../../settings/components/github-mark";

const KIND_CLASS = {
  approved: "bg-success/10 text-success",
  changes_requested: "bg-destructive/10 text-destructive",
  review_comment: "bg-warning/10 text-warning",
  pr_comment: "bg-muted text-muted-foreground",
} as const;
export type GitHubFeedback = { kind: keyof typeof KIND_CLASS; login: string; url: string; origin: string; repo: string; number: string };
export function githubFeedbackOf(entry: Pick<TimelineEntry, "actor_source" | "actor_source_label">): GitHubFeedback | null {
  const [kind = "", login = "", url = "", ...rest] = entry.actor_source === "github" ? (entry.actor_source_label ?? "").split(" ") : [];
  const match = /^(https:\/\/[A-Za-z0-9.-]+(?::\d{1,5})?)\/[^/\s]+\/([^/\s]+)\/pull\/(\d+)#\S+$/.exec(url);
  if (rest.length > 0 || !login || !match || !Object.hasOwn(KIND_CLASS, kind)) return null;
  return { kind: kind as GitHubFeedback["kind"], login, url, origin: match[1] ?? "", repo: match[2] ?? "", number: match[3] ?? "" };
}
export function externalGitHubName(entry: Pick<TimelineEntry, "actor_type" | "actor_source" | "actor_source_label">): string | null {
  const login = entry.actor_type === "system" ? githubFeedbackOf(entry)?.login : undefined;
  return login ? `@${login}` : null;
}
// One header row: login (profile link), External when unlinked, kind, then the item link, which shrinks first; the kind never does. Phones give the row its own header line.
export function GitHubFeedbackLine({ feedback, external }: { feedback: GitHubFeedback; external: boolean }) {
  const { t } = useT("issues");
  const link = "min-w-0 text-label text-muted-foreground hover:text-foreground hover:underline";
  return (
    <span data-slot="comment-github-feedback" className="flex min-w-0 items-center gap-2 max-sm:order-last max-sm:basis-full">
      <a href={`${feedback.origin}/${encodeURIComponent(feedback.login)}`} target="_blank" rel="noreferrer noopener" className={cn("max-w-40 shrink-0 truncate", link)}>{`@${feedback.login}`}</a>
      {external && <span className="shrink-0 rounded-sm border px-1.5 text-caption text-muted-foreground">{t(($) => $.comment.github_source.external)}</span>}
      <span className={cn("inline-flex shrink-0 items-center gap-1.5 rounded-sm px-1.5 py-0.5 text-caption font-medium", KIND_CLASS[feedback.kind])}>
        <span aria-hidden className="size-1.5 shrink-0 rounded-full bg-current" /><span className="truncate">{t(($) => $.comment.github_source[feedback.kind])}</span></span>
      <a href={feedback.url} target="_blank" rel="noreferrer noopener" className={cn(link, "inline-flex min-w-3.5 shrink-[8] items-center gap-1")}><GitHubMark className="size-3.5 shrink-0" /><span className="truncate">{`GitHub · ${feedback.repo} #${feedback.number}`}</span></a>
    </span>
  );
}
