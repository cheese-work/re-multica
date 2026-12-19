import type { TimelineEntry } from "@multica/core/types";

/**
 * Comments mirrored from a linked pull request carry the server stamp
 * `actor_source: "github"` and the label "<kind> <login> <item URL>".
 * Same contract as web's `packages/views/issues/components/comment-github-feedback.tsx`.
 * The server resolves identity: `member` only when exactly one member of this
 * workspace verified the GitHub account, else `system`, shown by login.
 */
export const GITHUB_FEEDBACK_KINDS = ["approved", "changes_requested", "review_comment", "pr_comment"] as const;

export type GitHubFeedback = {
  kind: (typeof GITHUB_FEEDBACK_KINDS)[number];
  login: string;
  url: string;
  repo: string;
  number: string;
};

type SourceFields = Pick<TimelineEntry, "actor_source" | "actor_source_label">;

export function githubFeedbackOf(entry: SourceFields): GitHubFeedback | null {
  const [kind = "", login = "", url = "", ...rest] =
    entry.actor_source === "github" ? (entry.actor_source_label ?? "").split(" ") : [];
  const match = /^https:\/\/[^/\s]+\/[^/\s]+\/([^/\s]+)\/pull\/(\d+)#\S+$/.exec(url);
  const known = (GITHUB_FEEDBACK_KINDS as readonly string[]).includes(kind);
  if (rest.length > 0 || !login || !match || !known) return null;
  return { kind: kind as GitHubFeedback["kind"], login, url, repo: match[1] ?? "", number: match[2] ?? "" };
}

/** "@login" for a mirrored author with no verified member in this workspace, else null. */
export function externalGitHubName(entry: SourceFields & Pick<TimelineEntry, "actor_type">): string | null {
  const login = entry.actor_type === "system" ? githubFeedbackOf(entry)?.login : undefined;
  return login ? `@${login}` : null;
}

/** Display name for a comment author; a login never stands in for a member. */
export function commentAuthorName(
  entry: SourceFields & Pick<TimelineEntry, "actor_type" | "actor_id" | "actor_name">,
  getName: (type: string | null | undefined, id: string | null | undefined) => string,
): string {
  return externalGitHubName(entry) ?? (entry.actor_name || getName(entry.actor_type, entry.actor_id));
}
